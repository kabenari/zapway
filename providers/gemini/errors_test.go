package gemini

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

func TestMapError(t *testing.T) {
	body := func(code int, status, msg string) string {
		return `{"error":{"code":` + strconv.Itoa(code) + `,"message":"` + msg + `","status":"` + status + `"}}`
	}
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
		{"400 INVALID_ARGUMENT", 400, nil, body(400, "INVALID_ARGUMENT", "bad field"), gwerr.KindBadRequest, "INVALID_ARGUMENT", "bad field", 0},
		{"400 invalid API key is bad_request", 400, nil,
			`{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID","domain":"googleapis.com"}]}}`,
			gwerr.KindBadRequest, "INVALID_ARGUMENT", "API key not valid. Please pass a valid API key.", 0},
		{"401", 401, nil, body(401, "UNAUTHENTICATED", "no creds"), gwerr.KindAuth, "UNAUTHENTICATED", "no creds", 0},
		{"403", 403, nil, body(403, "PERMISSION_DENIED", "denied"), gwerr.KindAuth, "PERMISSION_DENIED", "denied", 0},
		{"404", 404, nil, body(404, "NOT_FOUND", "model not found"), gwerr.KindBadRequest, "NOT_FOUND", "model not found", 0},
		{"408", 408, nil, body(408, "DEADLINE_EXCEEDED", "slow"), gwerr.KindRetryable, "DEADLINE_EXCEEDED", "slow", 0},
		{"429", 429, nil, body(429, "RESOURCE_EXHAUSTED", "quota"), gwerr.KindQuota, "RESOURCE_EXHAUSTED", "quota", 0},
		{"429 with Retry-After seconds", 429, http.Header{"Retry-After": {"7"}}, body(429, "RESOURCE_EXHAUSTED", "quota"), gwerr.KindQuota, "RESOURCE_EXHAUSTED", "quota", 7 * time.Second},
		{"500", 500, nil, body(500, "INTERNAL", "oops"), gwerr.KindRetryable, "INTERNAL", "oops", 0},
		{"503", 503, nil, body(503, "UNAVAILABLE", "busy"), gwerr.KindRetryable, "UNAVAILABLE", "busy", 0},
		{"504", 504, nil, body(504, "DEADLINE_EXCEEDED", "timed out"), gwerr.KindRetryable, "DEADLINE_EXCEEDED", "timed out", 0},
		{"HTTP status decides over the body status", 503, nil, body(503, "INVALID_ARGUMENT", "m"), gwerr.KindRetryable, "INVALID_ARGUMENT", "m", 0},
		{"redirect status is upstream", 302, nil, ``, gwerr.KindUpstream, "", unparseableMessage, 0},
		{"html body uses the fixed message", 502, nil, `<html><body>Bad gateway <b>secret prompt echo</b></body></html>`, gwerr.KindRetryable, "", unparseableMessage, 0},
		{"empty body uses the fixed message", 503, nil, ``, gwerr.KindRetryable, "", unparseableMessage, 0},
		{"JSON without an error object uses the fixed message", 400, nil, `{"candidates":[]}`, gwerr.KindBadRequest, "", unparseableMessage, 0},
		{"error as a string uses the fixed message", 400, nil, `{"error":"plain"}`, gwerr.KindBadRequest, "", unparseableMessage, 0},
		{"error without a status has no code", 500, nil, `{"error":{"code":500,"message":"m"}}`, gwerr.KindRetryable, "", "m", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.header
			if h == nil {
				h = http.Header{}
			}
			resp := &http.Response{StatusCode: tc.status, Header: h}
			for name, e := range map[string]*gwerr.Error{"mapError": mapError(resp, []byte(tc.body)), "Adapter.MapError": New().(*Adapter).MapError(resp, []byte(tc.body))} {
				if e.Kind != tc.wantKind || e.Code != tc.wantCode || e.Message != tc.wantMsg || e.Status != tc.status || e.RetryAfter != tc.retry {
					t.Errorf("%s: got %+v", name, e)
				}
				if strings.Contains(e.Message, "<html") || strings.Contains(e.Message, "secret prompt") || strings.Contains(e.Error(), "secret prompt") {
					t.Errorf("%s: error contains the raw body: %q", name, e.Error())
				}
			}
		})
	}

	t.Run("message truncated", func(t *testing.T) {
		e := mapError(&http.Response{StatusCode: 400, Header: http.Header{}}, []byte(body(400, "INVALID_ARGUMENT", strings.Repeat("é", 2000))))
		if len(e.Message) > gwerr.MaxMessageLen {
			t.Errorf("len = %d", len(e.Message))
		}
	})
	t.Run("Retry-After date", func(t *testing.T) {
		when := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
		e := mapError(&http.Response{StatusCode: 503, Header: http.Header{"Retry-After": {when}}}, []byte(`{}`))
		if e.RetryAfter < 60*time.Second || e.RetryAfter > 91*time.Second {
			t.Errorf("RetryAfter = %v", e.RetryAfter)
		}
	})
}

// TestStreamErrorKinds covers an error object inside a 200 stream, which has no
// HTTP status: the gRPC-style status decides the kind.
func TestStreamErrorKinds(t *testing.T) {
	tests := []struct {
		status string
		want   gwerr.Kind
	}{
		{"RESOURCE_EXHAUSTED", gwerr.KindQuota},
		{"UNAUTHENTICATED", gwerr.KindAuth},
		{"PERMISSION_DENIED", gwerr.KindAuth},
		{"INVALID_ARGUMENT", gwerr.KindBadRequest},
		{"NOT_FOUND", gwerr.KindBadRequest},
		{"FAILED_PRECONDITION", gwerr.KindBadRequest},
		{"UNAVAILABLE", gwerr.KindRetryable},
		{"DEADLINE_EXCEEDED", gwerr.KindRetryable},
		{"INTERNAL", gwerr.KindRetryable},
		{"ABORTED", gwerr.KindRetryable},
		{"UNKNOWN", gwerr.KindUpstream},
		{"SOMETHING_NEW", gwerr.KindUpstream},
		{"", gwerr.KindUpstream},
	}
	for _, tc := range tests {
		t.Run(tc.status, func(t *testing.T) {
			e := streamError([]byte(`{"error":{"code":0,"message":"m","status":"` + tc.status + `"}}`))
			if e.Kind != tc.want || e.Status != 0 || e.Code != tc.status || e.Message != "m" {
				t.Errorf("got %+v, want kind %s status 0 code %q message m", e, tc.want, tc.status)
			}
		})
	}
	t.Run("unparseable frame", func(t *testing.T) {
		for _, f := range []string{`not json secret prompt echo`, `{"error":"plain"}`, `{}`} {
			e := streamError([]byte(f))
			if e.Kind != gwerr.KindUpstream || e.Message != unparseableMessage {
				t.Errorf("%q: got %+v", f, e)
			}
		}
	})
}
