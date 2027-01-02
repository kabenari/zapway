package dataplane

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"
)

type ctxKey int

const (
	ctxTraceID ctxKey = iota
	ctxReqInfo
)

// Response headers set by the gateway.
const (
	headerTraceID  = "x-gw-trace-id"
	headerProvider = "x-gw-provider"
	// headerRouteReason says why a headroom config picked as it did.
	headerRouteReason = "x-gw-route-reason"
	headerMetadata    = "x-gw-metadata"
	headerCost        = "x-gw-cost" // non-stream, priced responses only

	// headerBudgetExhausted names the scope (key, team or org) whose budget
	// refused a request, on the 429.
	headerBudgetExhausted = "x-gw-budget-exhausted"
	// headerWarning carries a non-fatal gateway notice, for example
	// max_tokens_clamped when strict budget mode lowered the output limit.
	headerWarning = "x-gw-warning"
)

// reqInfo is what the request log line reports about one request. The chat
// handler fills it in; it is only touched by the request goroutine.
type reqInfo struct {
	keyID, provider, model string
	stream                 bool
	outcome, usageSource   string
	inTokens, outTokens    int
	attempts, fallbacks    int
}

func traceIDFrom(ctx context.Context) string {
	s, _ := ctx.Value(ctxTraceID).(string)
	return s
}

func reqInfoFrom(ctx context.Context) *reqInfo {
	if ri, ok := ctx.Value(ctxReqInfo).(*reqInfo); ok {
		return ri
	}
	return &reqInfo{} // outside the chain: a throwaway keeps callers nil-safe
}

// statusWriter records the status and bytes written. Unwrap lets
// http.NewResponseController reach the real writer for Flush.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	// tee keeps a copy of what reaches the client, up to teeLimit bytes. It is
	// set only for a traced request.
	tee     *bytes.Buffer
	teeFull bool
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	if w.tee != nil {
		room := teeLimit - w.tee.Len()
		if n > room {
			w.teeFull = true
		}
		w.tee.Write(b[:min(n, max(room, 0))])
	}
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func asStatusWriter(w http.ResponseWriter) *statusWriter {
	if sw, ok := w.(*statusWriter); ok {
		return sw
	}
	return &statusWriter{ResponseWriter: w}
}

// chain wraps h with the data-plane middleware, outermost first:
// recoverPanic, traceID, requestLog, bodyLimit.
func chain(h http.Handler, log *slog.Logger, now func() time.Time, maxBody int64, bodyTimeout time.Duration) http.Handler {
	h = bodyLimit(h, maxBody, bodyTimeout)
	h = requestLog(h, log, now)
	h = traceID(h)
	h = recoverPanic(h, log)
	return h
}

// recoverPanic turns a handler panic into a 500 internal_error JSON when no
// header has gone out, and aborts the connection otherwise. It logs the panic
// value and stack, never request data.
func recoverPanic(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := asStatusWriter(w)
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if rec == http.ErrAbortHandler { //nolint:errorlint // sentinel panic value, not an error chain
				panic(rec)
			}
			log.ErrorContext(r.Context(), "handler panic",
				"trace_id", traceIDFrom(r.Context()), "panic", rec, "stack", string(debug.Stack()))
			if sw.status == 0 {
				writeError(sw, apiError{Status: http.StatusInternalServerError, Type: typeAPI, Code: "internal_error", Message: "The gateway hit an internal error."})
				return
			}
			panic(http.ErrAbortHandler)
		}()
		next.ServeHTTP(sw, r)
	})
}

func newTraceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error on supported platforms
	return hex.EncodeToString(b[:])
}

// traceID generates a fresh id per request. An inbound x-gw-trace-id is
// ignored: it is caller-controlled.
func traceID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newTraceID()
		w.Header().Set(headerTraceID, id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxTraceID, id)))
	})
}

// requestLog emits one line per request when the handler returns, including
// when it panics. It never logs headers, bodies, tokens or credentials.
func requestLog(next http.Handler, log *slog.Logger, now func() time.Time) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := asStatusWriter(w)
		ri := &reqInfo{}
		start := now()
		ctx := context.WithValue(r.Context(), ctxReqInfo, ri)
		defer func() {
			rec := recover()
			status := sw.status
			if rec != nil {
				status = http.StatusInternalServerError
			}
			log.LogAttrs(ctx, slog.LevelInfo, "request",
				slog.String("trace_id", traceIDFrom(ctx)),
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", status),
				slog.Int64("duration_ms", now().Sub(start).Milliseconds()),
				slog.String("key_id", ri.keyID),
				slog.String("provider", ri.provider),
				slog.String("model", ri.model),
				slog.Bool("stream", ri.stream),
				slog.String("outcome", ri.outcome),
				slog.String("usage_source", ri.usageSource),
				slog.Int("input_tokens", ri.inTokens),
				slog.Int("output_tokens", ri.outTokens),
				slog.Int("attempts", ri.attempts),
				slog.Int("fallbacks", ri.fallbacks),
			)
			if rec != nil {
				panic(rec)
			}
		}()
		next.ServeHTTP(sw, r.WithContext(ctx))
	})
}

// bodyLimit caps the request body and the time it may take to arrive. The
// deadline is on the connection's reads only and is lifted once the body is in,
// so it never cuts a response. A request without a body gets none: the server
// is already reading to detect a disconnect, and a deadline would fire on that.
func bodyLimit(next http.Handler, max int64, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 {
			rc := http.NewResponseController(w)
			// Writers without deadlines (test recorders) are read as before.
			if rc.SetReadDeadline(time.Now().Add(timeout)) == nil {
				r.Body = &deadlineBody{ReadCloser: r.Body, rc: rc}
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, max)
		next.ServeHTTP(w, r)
	})
}

// deadlineBody clears the read deadline when the body has been read in full.
type deadlineBody struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		_ = b.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}
