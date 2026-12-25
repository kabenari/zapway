package gwerr_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

func TestFromStatus(t *testing.T) {
	future := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
	zero := func(d time.Duration) bool { return d == 0 }
	tests := []struct {
		name      string
		status    int
		header    http.Header
		wantKind  gwerr.Kind
		wantRetry func(time.Duration) bool
	}{
		{"401 is auth", 401, nil, gwerr.KindAuth, nil},
		{"403 is auth", 403, nil, gwerr.KindAuth, nil},
		{"429 is quota", 429, nil, gwerr.KindQuota, nil},
		{"408 is retryable", 408, nil, gwerr.KindRetryable, nil},
		{"425 is retryable", 425, nil, gwerr.KindRetryable, nil},
		{"500 is retryable", 500, nil, gwerr.KindRetryable, nil},
		{"502 is retryable", 502, nil, gwerr.KindRetryable, nil},
		{"503 is retryable", 503, nil, gwerr.KindRetryable, nil},
		{"504 is retryable", 504, nil, gwerr.KindRetryable, nil},
		{"529 is retryable", 529, nil, gwerr.KindRetryable, nil},
		{"400 is bad_request", 400, nil, gwerr.KindBadRequest, nil},
		{"404 is bad_request", 404, nil, gwerr.KindBadRequest, nil},
		{"422 is bad_request", 422, nil, gwerr.KindBadRequest, nil},
		{"505 is upstream", 505, nil, gwerr.KindUpstream, nil},
		{"302 is upstream", 302, nil, gwerr.KindUpstream, nil},
		{"Retry-After seconds", 429, http.Header{"Retry-After": {"7"}}, gwerr.KindQuota,
			func(d time.Duration) bool { return d == 7*time.Second }},
		{"Retry-After HTTP date", 503, http.Header{"Retry-After": {future}}, gwerr.KindRetryable,
			func(d time.Duration) bool { return d > 60*time.Second && d <= 90*time.Second }},
		{"negative Retry-After is zero", 429, http.Header{"Retry-After": {"-5"}}, gwerr.KindQuota, zero},
		{"garbage Retry-After is zero", 429, http.Header{"Retry-After": {"soon"}}, gwerr.KindQuota, zero},
		{"past HTTP date is zero", 429, http.Header{"Retry-After": {"Mon, 02 Jan 2006 15:04:05 GMT"}}, gwerr.KindQuota, zero},
		{"huge Retry-After is zero", 429, http.Header{"Retry-After": {"99999999999999"}}, gwerr.KindQuota, zero},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := gwerr.FromStatus(tc.status, tc.header, "c", "m")
			if e.Kind != tc.wantKind || e.Status != tc.status || e.Code != "c" || e.Message != "m" {
				t.Fatalf("FromStatus = %+v, want kind %s status %d", e, tc.wantKind, tc.status)
			}
			if tc.wantRetry != nil && !tc.wantRetry(e.RetryAfter) {
				t.Fatalf("RetryAfter = %v", e.RetryAfter)
			}
		})
	}
}

func TestNewTruncatesMessage(t *testing.T) {
	long := strings.Repeat("é", gwerr.MaxMessageLen) // 2 bytes per rune
	e := gwerr.New(gwerr.KindUpstream, 0, "", long)
	if len(e.Message) > gwerr.MaxMessageLen {
		t.Fatalf("message is %d bytes", len(e.Message))
	}
	if strings.ToValidUTF8(e.Message, "") != e.Message {
		t.Fatal("truncation split a rune")
	}
	short := gwerr.New(gwerr.KindUpstream, 0, "", "ok")
	if short.Message != "ok" {
		t.Fatalf("short message changed: %q", short.Message)
	}
}

func TestErrorStringAndLogOmitMessage(t *testing.T) {
	e := gwerr.New(gwerr.KindQuota, 429, "rate_limit", "message-text-secret")
	e.Err = errors.New("cause-text-secret")
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "err", e)
	outputs := map[string]string{
		"Error":   e.Error(),
		"%v":      fmt.Sprintf("%v", e),
		"%+v":     fmt.Sprintf("%+v", e),
		"%#v":     fmt.Sprintf("%#v", e),
		"%s":      fmt.Sprintf("%s", e),
		"slog":    buf.String(),
		"wrapped": fmt.Sprintf("%v", fmt.Errorf("op: %w", e)),
	}
	for name, out := range outputs {
		if strings.Contains(out, "message-text-secret") || strings.Contains(out, "cause-text-secret") {
			t.Errorf("%s leaks message or cause: %q", name, out)
		}
		for _, want := range []string{"quota", "429", "rate_limit"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s = %q, missing %q", name, out, want)
			}
		}
	}
}

func TestKindOf(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want gwerr.Kind
	}{
		{"nil is empty", nil, ""},
		{"direct *Error", gwerr.New(gwerr.KindAuth, 401, "", ""), gwerr.KindAuth},
		{"wrapped *Error is found", fmt.Errorf("op: %w", gwerr.New(gwerr.KindQuota, 429, "", "")), gwerr.KindQuota},
		{"plain error is upstream", errors.New("boom"), gwerr.KindUpstream},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := gwerr.KindOf(tc.err); got != tc.want {
				t.Fatalf("KindOf = %q, want %q", got, tc.want)
			}
		})
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

var _ net.Error = timeoutErr{}

func TestFromTransport(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want gwerr.Kind
	}{
		{"net timeout is retryable", timeoutErr{}, gwerr.KindRetryable},
		{"unexpected EOF is retryable", io.ErrUnexpectedEOF, gwerr.KindRetryable},
		{"deadline exceeded is retryable", context.DeadlineExceeded, gwerr.KindRetryable},
		{"other is upstream", errors.New("decode: bad json"), gwerr.KindUpstream},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := gwerr.FromTransport(tc.err)
			if e.Kind != tc.want || e.Status != 0 || !errors.Is(e, tc.err) {
				t.Fatalf("FromTransport = %+v, want %s", e, tc.want)
			}
		})
	}
	if gwerr.FromTransport(nil) != nil {
		t.Fatal("FromTransport(nil) must be nil")
	}
}

func TestErrorUnwrap(t *testing.T) {
	cause := io.ErrUnexpectedEOF
	e := gwerr.Wrap(gwerr.KindRetryable, cause)
	wrapped := fmt.Errorf("op: %w", e)
	if !errors.Is(wrapped, cause) {
		t.Fatal("errors.Is cannot see the cause")
	}
	var got *gwerr.Error
	if !errors.As(wrapped, &got) || got != e {
		t.Fatal("errors.As cannot find *Error")
	}
}
