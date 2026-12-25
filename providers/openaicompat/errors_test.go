package openaicompat

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

func TestDefaultMapError(t *testing.T) {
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
		{"error object", 401, nil, `{"error":{"message":"bad key","type":"invalid_request_error","code":"invalid_api_key"}}`, gwerr.KindAuth, "invalid_api_key", "bad key", 0},
		{"error string", 500, nil, `{"error":"model crashed"}`, gwerr.KindRetryable, "", "model crashed", 0},
		{"top-level shape", 400, nil, `{"object":"error","message":"too long","type":"BadRequestError","code":400}`, gwerr.KindBadRequest, "400", "too long", 0},
		{"numeric code", 429, nil, `{"error":{"message":"m","code":429}}`, gwerr.KindQuota, "429", "m", 0},
		{"null code falls back to type", 404, nil, `{"error":{"message":"no model","type":"not_found_error","code":null}}`, gwerr.KindBadRequest, "not_found_error", "no model", 0},
		{"html body", 502, nil, `<html><body>Bad gateway <b>secret prompt echo</b></body></html>`, gwerr.KindRetryable, "", unparseableMessage, 0},
		{"empty body", 503, nil, ``, gwerr.KindRetryable, "", unparseableMessage, 0},
		{"Retry-After seconds", 429, http.Header{"Retry-After": {"7"}}, `{"error":{"message":"m","code":"rate_limit_exceeded"}}`, gwerr.KindQuota, "rate_limit_exceeded", "m", 7 * time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.header
			if h == nil {
				h = http.Header{}
			}
			e := DefaultMapError(&http.Response{StatusCode: tc.status, Header: h}, []byte(tc.body))
			if e.Kind != tc.wantKind || e.Code != tc.wantCode || e.Message != tc.wantMsg || e.Status != tc.status || e.RetryAfter != tc.retry {
				t.Errorf("got %+v", e)
			}
			if strings.Contains(e.Message, "<html") || strings.Contains(e.Message, "secret prompt") {
				t.Errorf("message contains the raw body: %q", e.Message)
			}
		})
	}

	t.Run("message truncated", func(t *testing.T) {
		body := `{"error":{"message":"` + strings.Repeat("é", 2000) + `"}}`
		e := DefaultMapError(&http.Response{StatusCode: 400, Header: http.Header{}}, []byte(body))
		if len(e.Message) > gwerr.MaxMessageLen {
			t.Errorf("len = %d", len(e.Message))
		}
	})
	t.Run("Retry-After date", func(t *testing.T) {
		when := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
		e := DefaultMapError(&http.Response{StatusCode: 503, Header: http.Header{"Retry-After": {when}}}, []byte(`{}`))
		if e.RetryAfter < 60*time.Second || e.RetryAfter > 91*time.Second {
			t.Errorf("RetryAfter = %v", e.RetryAfter)
		}
	})
}

// TestDefaultMapErrorOn2xxEnvelope covers a server that answers 200 and then
// sends an error envelope: the kind comes from the code, not the status.
func TestDefaultMapErrorOn2xxEnvelope(t *testing.T) {
	resp := &http.Response{StatusCode: 200, Header: http.Header{}}
	got := DefaultMapError(resp, []byte(`{"error":{"message":"out of credit","type":"insufficient_quota","code":"insufficient_quota"}}`))
	if got.Kind != gwerr.KindQuota || got.Status != 0 || got.Code != "insufficient_quota" {
		t.Errorf("got kind=%q status=%d code=%q, want quota 0 insufficient_quota", got.Kind, got.Status, got.Code)
	}
	framed := DefaultMapError(resp, []byte("data: {\"error\":{\"message\":\"m\",\"code\":\"rate_limit_exceeded\"}}\n\n"))
	if framed.Kind != gwerr.KindQuota || framed.Status != 0 {
		t.Errorf("SSE-framed envelope: kind=%q status=%d, want quota 0", framed.Kind, framed.Status)
	}
	plain := DefaultMapError(resp, []byte(`{"id":"x","choices":[]}`))
	if plain.Kind != gwerr.KindUpstream {
		t.Errorf("non-envelope 2xx body: kind=%q, want upstream", plain.Kind)
	}
}

func TestInStreamErrorKinds(t *testing.T) {
	tests := []struct {
		frame string
		want  gwerr.Kind
	}{
		{`{"error":{"code":"rate_limit_exceeded","message":"m"}}`, gwerr.KindQuota},
		{`{"error":{"code":"insufficient_quota","message":"m"}}`, gwerr.KindQuota},
		{`{"error":{"type":"rate_limit_error","message":"m"}}`, gwerr.KindQuota},
		{`{"error":{"code":"server_error","message":"m"}}`, gwerr.KindRetryable},
		{`{"error":{"type":"overloaded_error","message":"m"}}`, gwerr.KindRetryable},
		{`{"error":{"code":"timeout","message":"m"}}`, gwerr.KindRetryable},
		{`{"error":{"code":"service_unavailable","message":"m"}}`, gwerr.KindRetryable},
		{`{"error":{"code":"invalid_api_key","message":"m"}}`, gwerr.KindAuth},
		{`{"error":{"type":"authentication_error","message":"m"}}`, gwerr.KindAuth},
		{`{"error":{"type":"permission_error","message":"m"}}`, gwerr.KindAuth},
		{`{"error":{"type":"invalid_request_error","message":"m"}}`, gwerr.KindBadRequest},
		{`{"error":{"code":"context_length_exceeded","message":"m"}}`, gwerr.KindBadRequest},
		{`{"error":{"code":503,"message":"m"}}`, gwerr.KindRetryable},
		{`{"error":{"code":429,"message":"m"}}`, gwerr.KindQuota},
		{`{"error":{"code":"something_new","message":"m"}}`, gwerr.KindUpstream},
		{`{"error":{"message":"no code at all"}}`, gwerr.KindUpstream},
		{`{"error":"plain text"}`, gwerr.KindUpstream},
		{`{"error":[1]}`, gwerr.KindUpstream},
	}
	for _, tc := range tests {
		t.Run(tc.frame, func(t *testing.T) {
			if got := streamError([]byte(tc.frame)); got.Kind != tc.want {
				t.Errorf("kind = %s, want %s", got.Kind, tc.want)
			}
		})
	}
}
