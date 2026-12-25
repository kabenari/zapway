// Package gwerr is the normalised provider error. Adapters map every upstream
// failure to *Error so the router can retry, fall back or give up on the Kind
// alone and never on string matching.
//
// The package imports only the standard library so out-of-tree provider
// plugins can use it.
package gwerr

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Kind classifies a provider failure. The router decides on Kind and never on
// strings.
type Kind string

// Error kinds.
const (
	// KindRetryable is transient: 5xx, 408, 425, 529, network error, timeout.
	// Retry the same target.
	KindRetryable Kind = "retryable"
	// KindAuth is 401 or 403: the credential was rejected. Never retry the
	// same credential.
	KindAuth Kind = "auth"
	// KindQuota is 429 or insufficient quota. Cool the credential down and
	// fall back.
	KindQuota Kind = "quota"
	// KindBadRequest is any other 4xx: the request is wrong, so retrying or
	// falling back cannot help.
	KindBadRequest Kind = "bad_request"
	// KindUpstream is anything else: an unparseable reply or unexpected
	// status. It is fallback-eligible and not retried.
	KindUpstream Kind = "upstream"
)

// MaxMessageLen caps Error.Message, in bytes.
const MaxMessageLen = 512

// Error is a provider failure normalised for the router and the ingress layer.
type Error struct {
	Kind       Kind
	Status     int           // upstream HTTP status; 0 when there was none (transport, decode)
	Code       string        // provider error code or type, for example "rate_limit_exceeded"
	Message    string        // provider message, truncated to MaxMessageLen
	RetryAfter time.Duration // from Retry-After when the provider sent one; 0 otherwise
	Err        error         // underlying cause; reachable by errors.Is/As, never serialised
}

// Error returns "gwerr: <kind> status=<n> code=<c>". It leaves out Message and
// the cause, because providers sometimes echo prompt text.
func (e *Error) Error() string {
	if e == nil {
		return "gwerr: <nil>"
	}
	var b strings.Builder
	b.WriteString("gwerr: ")
	b.WriteString(string(e.Kind))
	if e.Status != 0 {
		b.WriteString(" status=")
		b.WriteString(strconv.Itoa(e.Status))
	}
	if e.Code != "" {
		b.WriteString(" code=")
		b.WriteString(e.Code)
	}
	return b.String()
}

// GoString keeps %#v from printing Message or the cause: it returns Error().
func (e *Error) GoString() string { return e.Error() }

// Unwrap returns the underlying cause.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// LogValue implements slog.LogValuer. It never includes Message or the cause text.
func (e *Error) LogValue() slog.Value {
	if e == nil {
		return slog.StringValue("<nil>")
	}
	return slog.GroupValue(
		slog.String("kind", string(e.Kind)),
		slog.Int("status", e.Status),
		slog.String("code", e.Code),
		slog.Int64("retry_after_ms", e.RetryAfter.Milliseconds()),
	)
}

// New builds an Error. It truncates message to MaxMessageLen on a rune boundary.
func New(kind Kind, status int, code, message string) *Error {
	return &Error{Kind: kind, Status: status, Code: code, Message: truncate(message)}
}

// Wrap builds an Error of the given kind around a cause.
func Wrap(kind Kind, err error) *Error {
	return &Error{Kind: kind, Err: err}
}

func truncate(s string) string {
	if len(s) <= MaxMessageLen {
		return s
	}
	cut := MaxMessageLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// FromStatus classifies an upstream HTTP status. It is the default mapping for
// Provider.MapError.
//
// 401 and 403 are auth; 429 is quota; 408, 425, 500-504 and 529 are
// retryable; other 4xx are bad_request; everything else is upstream.
// Retry-After is read from h as delta-seconds or an HTTP date.
func FromStatus(status int, h http.Header, code, message string) *Error {
	e := New(kindForStatus(status), status, code, message)
	if h != nil {
		e.RetryAfter = parseRetryAfter(h.Get("Retry-After"), time.Now())
	}
	return e
}

func kindForStatus(status int) Kind {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return KindAuth
	case status == http.StatusTooManyRequests:
		return KindQuota
	case status == http.StatusRequestTimeout, status == http.StatusTooEarly,
		status >= 500 && status <= 504, status == 529:
		return KindRetryable
	case status >= 400 && status < 500:
		return KindBadRequest
	default:
		return KindUpstream
	}
}

// maxRetryAfterSeconds keeps the Duration conversion from overflowing.
const maxRetryAfterSeconds = 365 * 24 * 3600

func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs <= 0 || secs > maxRetryAfterSeconds {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

// FromTransport classifies a failure with no HTTP response. Net errors,
// timeouts and EOF mid-body are KindRetryable; anything else is KindUpstream.
// Callers check ctx.Err() first: a cancelled caller context is not a provider
// failure and must not be classified.
func FromTransport(err error) *Error {
	if err == nil {
		return nil
	}
	var ne net.Error
	switch {
	case errors.As(err, &ne),
		errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, io.EOF),
		errors.Is(err, context.DeadlineExceeded):
		return Wrap(KindRetryable, err)
	default:
		return Wrap(KindUpstream, err)
	}
}

// KindOf returns the Kind of the first *Error in err's chain, KindUpstream for
// any other non-nil error, and "" for nil.
func KindOf(err error) Kind {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) && e != nil {
		return e.Kind
	}
	return KindUpstream
}
