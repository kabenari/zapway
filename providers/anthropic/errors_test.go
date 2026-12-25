package anthropic

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

func errBody(typ, msg string) string {
	return `{"type":"error","error":{"type":"` + typ + `","message":"` + msg + `"},"request_id":"req_011CSHoEeqs5C35K2UUqR7Fy"}`
}

func TestMapError(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		header   http.Header
		body     string
		wantKind gwerr.Kind
		wantCode string
		wantMsg  string
		retry    time.Duration
	}{
		{"400 invalid_request_error", 400, nil, errBody("invalid_request_error", "max_tokens: too big"), gwerr.KindBadRequest, "invalid_request_error", "max_tokens: too big", 0},
		{"401 authentication_error", 401, nil, errBody("authentication_error", "invalid x-api-key"), gwerr.KindAuth, "authentication_error", "invalid x-api-key", 0},
		{"403 permission_error", 403, nil, errBody("permission_error", "not allowed"), gwerr.KindAuth, "permission_error", "not allowed", 0},
		{"404 not_found_error", 404, nil, errBody("not_found_error", "model: x"), gwerr.KindBadRequest, "not_found_error", "model: x", 0},
		{"408", 408, nil, errBody("timeout_error", "slow"), gwerr.KindRetryable, "timeout_error", "slow", 0},
		{"413 request_too_large", 413, nil, errBody("request_too_large", "too big"), gwerr.KindBadRequest, "request_too_large", "too big", 0},
		{"422", 422, nil, errBody("invalid_request_error", "bad"), gwerr.KindBadRequest, "invalid_request_error", "bad", 0},
		{"429 rate_limit_error", 429, nil, errBody("rate_limit_error", "slow down"), gwerr.KindQuota, "rate_limit_error", "slow down", 0},
		{"500 api_error", 500, nil, errBody("api_error", "oops"), gwerr.KindRetryable, "api_error", "oops", 0},
		{"502", 502, nil, errBody("api_error", "bad gateway"), gwerr.KindRetryable, "api_error", "bad gateway", 0},
		{"503", 503, nil, errBody("api_error", "unavailable"), gwerr.KindRetryable, "api_error", "unavailable", 0},
		{"504", 504, nil, errBody("timeout_error", "gateway timeout"), gwerr.KindRetryable, "timeout_error", "gateway timeout", 0},
		{"529 overloaded_error", 529, nil, errBody("overloaded_error", "Overloaded"), gwerr.KindRetryable, "overloaded_error", "Overloaded", 0},
		{"other 4xx", 418, nil, errBody("invalid_request_error", "teapot"), gwerr.KindBadRequest, "invalid_request_error", "teapot", 0},
		{"3xx is upstream", 302, nil, ``, gwerr.KindUpstream, "", unparseableMessage, 0},
		{"Retry-After seconds", 429, http.Header{"Retry-After": {"7"}}, errBody("rate_limit_error", "m"), gwerr.KindQuota, "rate_limit_error", "m", 7 * time.Second},
		{"html body", 502, nil, `<html><body>Bad gateway <b>secret prompt echo</b></body></html>`, gwerr.KindRetryable, "", unparseableMessage, 0},
		{"empty body", 503, nil, ``, gwerr.KindRetryable, "", unparseableMessage, 0},
		{"json of the wrong shape", 400, nil, `{"message":"secret prompt echo"}`, gwerr.KindBadRequest, "", unparseableMessage, 0},
		{"json without the error type tag", 400, nil, `{"error":{"type":"invalid_request_error","message":"secret prompt echo"}}`, gwerr.KindBadRequest, "", unparseableMessage, 0},
		{"truncated json", 500, nil, `{"type":"error","error":{"type":"api_error","message":"secret prompt echo`, gwerr.KindRetryable, "", unparseableMessage, 0},
	}
	a := New().(*Adapter)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.header
			if h == nil {
				h = http.Header{}
			}
			resp := &http.Response{StatusCode: tc.status, Header: h}
			for name, e := range map[string]*gwerr.Error{"mapError": mapError(resp, []byte(tc.body)), "Adapter.MapError": a.MapError(resp, []byte(tc.body))} {
				if e.Kind != tc.wantKind || e.Code != tc.wantCode || e.Message != tc.wantMsg || e.Status != tc.status || e.RetryAfter != tc.retry {
					t.Errorf("%s: got %+v", name, e)
				}
				for _, out := range []string{e.Message, e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e)} {
					if strings.Contains(out, "req_011") {
						t.Errorf("%s: request_id leaked: %q", name, out)
					}
					if strings.Contains(out, "<html") || strings.Contains(out, "secret prompt") {
						t.Errorf("%s: raw body leaked: %q", name, out)
					}
				}
			}
		})
	}

	t.Run("message truncated", func(t *testing.T) {
		e := mapError(&http.Response{StatusCode: 400, Header: http.Header{}}, []byte(errBody("invalid_request_error", strings.Repeat("é", 2000))))
		if len(e.Message) > gwerr.MaxMessageLen {
			t.Errorf("len = %d", len(e.Message))
		}
	})
	t.Run("Retry-After date", func(t *testing.T) {
		when := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
		e := mapError(&http.Response{StatusCode: 529, Header: http.Header{"Retry-After": {when}}}, []byte(errBody("overloaded_error", "m")))
		if e.RetryAfter < 60*time.Second || e.RetryAfter > 91*time.Second {
			t.Errorf("RetryAfter = %v", e.RetryAfter)
		}
	})
}

// TestMapErrorStreamFrame covers error frames, which carry no HTTP status: the
// error type decides the kind.
func TestMapErrorStreamFrame(t *testing.T) {
	tests := []struct {
		typ  string
		want gwerr.Kind
	}{
		{"overloaded_error", gwerr.KindRetryable},
		{"api_error", gwerr.KindRetryable},
		{"timeout_error", gwerr.KindRetryable},
		{"rate_limit_error", gwerr.KindQuota},
		{"authentication_error", gwerr.KindAuth},
		{"permission_error", gwerr.KindAuth},
		{"invalid_request_error", gwerr.KindBadRequest},
		{"not_found_error", gwerr.KindBadRequest},
		{"request_too_large", gwerr.KindBadRequest},
		{"billing_error", gwerr.KindUpstream},
		{"", gwerr.KindUpstream},
	}
	for _, tc := range tests {
		t.Run("type "+tc.typ, func(t *testing.T) {
			e := streamError([]byte(errBody(tc.typ, "m")))
			if e.Kind != tc.want || e.Code != tc.typ || e.Message != "m" || e.Status != 0 {
				t.Errorf("got %+v, want kind %q", e, tc.want)
			}
			if strings.Contains(fmt.Sprintf("%+v %s", e, e.Message), "req_011") {
				t.Error("request_id leaked")
			}
		})
	}
	t.Run("unparseable frame is upstream with the fixed message", func(t *testing.T) {
		e := streamError([]byte(`{"oops":"secret prompt echo"}`))
		if e.Kind != gwerr.KindUpstream || e.Message != unparseableMessage {
			t.Errorf("got %+v", e)
		}
	})
	t.Run("2xx SSE body is classified like an error frame", func(t *testing.T) {
		body := "event: error\ndata: " + errBody("rate_limit_error", "slow") + "\n\n"
		e := mapError(&http.Response{StatusCode: 200, Header: http.Header{}}, []byte(body))
		if e.Kind != gwerr.KindQuota || e.Code != "rate_limit_error" {
			t.Errorf("got %+v", e)
		}
	})
}
