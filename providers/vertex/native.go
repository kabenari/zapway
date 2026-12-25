package vertex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/anthropic"
)

// maxNativeFrame caps the first SSE frame and any one line the usage tap holds.
const maxNativeFrame = 1 << 20

// rewriteMessagesBody turns an Anthropic Messages body into a rawPredict body.
// It edits only top-level keys, so every other field stays byte for byte
// (apart from insignificant whitespace) and thinking signatures, cache_control
// and server tools survive:
//   - model is removed (the URL carries it);
//   - anthropic_version is set to vertex-2023-10-16 when absent;
//   - stream stays as the client sent it.
//
// stream reports whether the client asked for a stream.
func rewriteMessagesBody(body []byte) (out []byte, stream bool, err error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, false, badRequest("", "request body must be a JSON object")
	}
	delete(fields, "model")
	if _, ok := fields["anthropic_version"]; !ok {
		fields["anthropic_version"] = json.RawMessage(`"` + claudeVersion + `"`)
	}
	if raw, ok := fields["stream"]; ok {
		if err := json.Unmarshal(raw, &stream); err != nil {
			return nil, false, badRequest("", "stream must be a boolean")
		}
	}
	out, err = json.Marshal(fields)
	if err != nil {
		return nil, false, badRequest("", "request body cannot be encoded")
	}
	return out, stream, nil
}

// nativeHeaders keeps the only client headers forwarded to Vertex.
func nativeHeaders(h http.Header) http.Header {
	out := http.Header{}
	if v := h.Values("anthropic-beta"); len(v) > 0 {
		out["Anthropic-Beta"] = append([]string(nil), v...)
	}
	return out
}

// claudePath resolves req.Model to the rawPredict or streamRawPredict path.
// A model of the google publisher is rejected: it cannot take a Messages body.
func (a *Adapter) claudePath(model string, stream bool) (string, error) {
	rt, err := resolveModel(model)
	if err != nil {
		return "", err
	}
	if rt.publisher != publisherAnthropic {
		return "", badRequest("messages_unsupported_model", "the model does not accept the Anthropic Messages format")
	}
	op := "rawPredict"
	if stream {
		op = "streamRawPredict"
	}
	return rt.path(a.settings, op), nil
}

var _ provider.NativeModelFilter = (*Adapter)(nil)

// SupportsNativeModel reports whether model is served by the Anthropic
// publisher, the only one that takes a Messages body.
func (a *Adapter) SupportsNativeModel(model string) bool {
	rt, err := resolveModel(model)
	return err == nil && rt.publisher == publisherAnthropic
}

// Messages sends an Anthropic Messages body through rawPredict and returns the
// reply as is. Streaming goes through MessagesStream.
func (a *Adapter) Messages(ctx context.Context, req *provider.NativeRequest) (*provider.NativeResponse, error) {
	body, _, err := rewriteMessagesBody(req.Body)
	if err != nil {
		return nil, err
	}
	path, err := a.claudePath(req.Model, false)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.send(ctx, path, body, "application/json", nativeHeaders(req.Header))
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readSuccess(ctx, resp.Body)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	a.report(credID, nil)
	return &provider.NativeResponse{
		Status: resp.StatusCode,
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   raw,
		Usage:  anthropic.UsageFromMessage(raw),
	}, nil
}

// MessagesStream opens streamRawPredict and passes its Anthropic SSE through
// unmodified. It reads the first complete frame before returning, so a status
// error, or an error frame first, is returned here, before any byte reaches
// the client.
func (a *Adapter) MessagesStream(ctx context.Context, req *provider.NativeRequest) (provider.NativeStream, error) {
	body, _, err := rewriteMessagesBody(req.Body)
	if err != nil {
		return nil, err
	}
	path, err := a.claudePath(req.Model, true)
	if err != nil {
		return nil, err
	}
	// streamRawPredict needs stream:true in the body whatever the client sent.
	body, err = forceStream(body)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.send(ctx, path, body, "text/event-stream", nativeHeaders(req.Header)) //nolint:bodyclose // closed by nativeStream.Close or below
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	st := &nativeStream{body: resp.Body}
	if perr := st.prime(); perr != nil {
		_ = st.Close()
		if cerr := ctx.Err(); cerr != nil {
			perr = cerr
		}
		a.report(credID, perr)
		return nil, perr
	}
	a.report(credID, nil)
	return st, nil
}

// forceStream sets stream:true in an already-rewritten body.
func forceStream(body []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, badRequest("", "request body must be a JSON object")
	}
	fields["stream"] = json.RawMessage("true")
	return json.Marshal(fields)
}

// nativeStream implements provider.NativeStream. Bytes pass through unchanged;
// a line tap reads usage from message_start and message_delta and notes
// message_stop. A transport end before message_stop appends one Anthropic
// error event, then EOF. A failed stream is never retried.
type nativeStream struct {
	body io.ReadCloser

	pre  bytes.Buffer // the primed first frame, then any synthesized error frame
	line []byte       // partial line carried between reads
	skip bool         // the current line exceeded maxNativeFrame: ignore it
	done bool

	usage   canonical.Usage
	sawUse  bool
	stopped bool

	closeOnce sync.Once
	closeErr  error
}

var _ provider.NativeStream = (*nativeStream)(nil)

// prime reads up to and including the first complete SSE frame. An error frame
// first, or a stream that ends before one, is returned as an error.
func (s *nativeStream) prime() error {
	buf := make([]byte, 4096)
	for {
		if i, n := frameEnd(s.pre.Bytes()); i >= 0 {
			frame := s.pre.Bytes()[:i+n]
			if data, isErr := errorFrame(frame); isErr {
				return anthropic.StreamError(data)
			}
			s.tap(s.pre.Bytes())
			return nil
		}
		if s.pre.Len() > maxNativeFrame {
			return gwerr.Wrap(gwerr.KindUpstream, errors.New("first stream frame exceeds the size limit"))
		}
		n, err := s.body.Read(buf)
		s.pre.Write(buf[:n])
		if err != nil {
			if errors.Is(err, io.EOF) {
				if i, _ := frameEnd(s.pre.Bytes()); i >= 0 {
					continue
				}
				err = io.ErrUnexpectedEOF
			}
			return gwerr.FromTransport(err)
		}
	}
}

// frameEnd returns the index where the first blank line starts and its length,
// or -1 when no frame is complete.
func frameEnd(b []byte) (idx, sepLen int) {
	best, bl := -1, 0
	for _, sep := range []string{"\r\n\r\n", "\n\n", "\r\r"} {
		if i := bytes.Index(b, []byte(sep)); i >= 0 && (best < 0 || i < best) {
			best, bl = i, len(sep)
		}
	}
	return best, bl
}

// errorFrame reports whether an SSE frame is an Anthropic error event and
// returns its data.
func errorFrame(frame []byte) (data []byte, isErr bool) {
	var event string
	var dataLines []string
	for _, ln := range strings.Split(strings.ReplaceAll(string(frame), "\r", ""), "\n") {
		switch {
		case strings.HasPrefix(ln, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(ln, "event:"))
		case strings.HasPrefix(ln, "data:"):
			dataLines = append(dataLines, strings.TrimPrefix(strings.TrimPrefix(ln, "data:"), " "))
		}
	}
	data = []byte(strings.Join(dataLines, "\n"))
	if event == "error" {
		return data, true
	}
	var t struct {
		Type string `json:"type"`
	}
	return data, json.Unmarshal(data, &t) == nil && t.Type == "error"
}

// Read yields the upstream bytes unmodified.
func (s *nativeStream) Read(p []byte) (int, error) {
	if s.pre.Len() > 0 {
		return s.pre.Read(p)
	}
	if s.done {
		return 0, io.EOF
	}
	n, err := s.body.Read(p)
	if n > 0 {
		s.tap(p[:n])
	}
	if err != nil {
		s.done = true
		switch {
		case errors.Is(err, io.EOF) && s.stopped:
			return n, io.EOF
		case errors.Is(err, io.EOF):
			s.writeError(gwerr.FromTransport(io.ErrUnexpectedEOF))
		default:
			s.writeError(gwerr.FromTransport(err))
		}
		if n > 0 {
			return n, nil
		}
		return s.pre.Read(p)
	}
	return n, nil
}

// Usage returns the usage seen so far; valid after Read returns EOF or an error.
func (s *nativeStream) Usage() *canonical.Usage {
	if !s.sawUse {
		return nil
	}
	u := s.usage
	return &u
}

// Close releases the connection. It is safe to call more than once.
func (s *nativeStream) Close() error {
	s.closeOnce.Do(func() { s.closeErr = s.body.Close() })
	return s.closeErr
}

// tap reads complete lines out of b and takes usage from their data.
func (s *nativeStream) tap(b []byte) {
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			if !s.skip {
				s.line = append(s.line, b...)
				if len(s.line) > maxNativeFrame {
					s.line, s.skip = nil, true
				}
			}
			return
		}
		if !s.skip {
			s.line = append(s.line, b[:i]...)
			s.dataLine(bytes.TrimRight(s.line, "\r"))
		}
		s.line, s.skip = s.line[:0], false
		b = b[i+1:]
	}
}

// dataLine takes usage from one SSE line when it is a message_start or
// message_delta data line.
func (s *nativeStream) dataLine(ln []byte) {
	rest, ok := bytes.CutPrefix(ln, []byte("data:"))
	if !ok {
		return
	}
	rest = bytes.TrimPrefix(rest, []byte(" "))
	var ev struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(rest, &ev) != nil {
		return
	}
	switch ev.Type {
	case "message_start", "message_delta":
		if u := anthropic.UsageFromMessage(rest); u != nil {
			s.merge(u)
		}
	case "message_stop":
		s.stopped = true
	}
}

// merge keeps the larger of each counter: message_delta usage is cumulative.
func (s *nativeStream) merge(u *canonical.Usage) {
	s.sawUse = true
	s.usage.PromptTokens = max(s.usage.PromptTokens, u.PromptTokens)
	s.usage.CompletionTokens = max(s.usage.CompletionTokens, u.CompletionTokens)
	s.usage.CachedTokens = max(s.usage.CachedTokens, u.CachedTokens)
	s.usage.CacheCreationTokens = max(s.usage.CacheCreationTokens, u.CacheCreationTokens)
	s.usage.TotalTokens = s.usage.PromptTokens + s.usage.CompletionTokens
}

// writeError queues one Anthropic-format error event.
func (s *nativeStream) writeError(err error) {
	typ, msg := "api_error", "upstream stream failed"
	var ge *gwerr.Error
	if errors.As(err, &ge) {
		switch ge.Kind {
		case gwerr.KindQuota:
			typ = "rate_limit_error"
		case gwerr.KindBadRequest:
			typ = "invalid_request_error"
		case gwerr.KindAuth:
			typ = "authentication_error"
		case gwerr.KindRetryable:
			typ = "overloaded_error"
		}
		msg = ge.Message
	}
	b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": msg}})
	fmt.Fprintf(&s.pre, "event: error\ndata: %s\n\n", b)
}
