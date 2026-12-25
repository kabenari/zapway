package azure

import (
	"net/http"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

func TestMapErrorRetryAfterHeaders(t *testing.T) {
	tests := []struct {
		name   string
		header http.Header
		want   time.Duration
	}{
		{"no header", http.Header{}, 0},
		{"retry-after-ms", http.Header{"Retry-After-Ms": {"1500"}}, 1500 * time.Millisecond},
		{"x-ms-retry-after-ms", http.Header{"X-Ms-Retry-After-Ms": {"250"}}, 250 * time.Millisecond},
		{"Retry-After wins", http.Header{"Retry-After": {"7"}, "Retry-After-Ms": {"1500"}}, 7 * time.Second},
		{"retry-after-ms wins over x-ms", http.Header{"Retry-After-Ms": {"100"}, "X-Ms-Retry-After-Ms": {"900"}}, 100 * time.Millisecond},
		{"unparseable ms falls through to the next header", http.Header{"Retry-After-Ms": {"soon"}, "X-Ms-Retry-After-Ms": {"900"}}, 900 * time.Millisecond},
		{"zero ms ignored", http.Header{"Retry-After-Ms": {"0"}}, 0},
		{"negative ms ignored", http.Header{"Retry-After-Ms": {"-5"}}, 0},
		{"absurd ms ignored", http.Header{"Retry-After-Ms": {"99999999999999999"}}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: 429, Header: tc.header}
			e := mapError(resp, []byte(`{"error":{"code":"429","message":"Requests to the deployment have exceeded the rate limit."}}`))
			if e == nil || e.Kind != gwerr.KindQuota {
				t.Fatalf("mapError = %+v, want quota", e)
			}
			if e.RetryAfter != tc.want {
				t.Errorf("RetryAfter = %v, want %v", e.RetryAfter, tc.want)
			}
		})
	}
}

func TestMapErrorContentFilterIsBadRequest(t *testing.T) {
	body := `{"error":{"code":"content_filter","message":"The response was filtered.","status":400,"innererror":{"code":"ResponsibleAIPolicyViolation"}}}`
	e := mapError(&http.Response{StatusCode: 400, Header: http.Header{}}, []byte(body))
	if e == nil || e.Kind != gwerr.KindBadRequest || e.Status != 400 {
		t.Fatalf("mapError = %+v, want bad_request 400", e)
	}
}

func TestMapErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   gwerr.Kind
	}{
		{401, gwerr.KindAuth}, {403, gwerr.KindAuth}, {404, gwerr.KindBadRequest},
		{429, gwerr.KindQuota}, {500, gwerr.KindRetryable}, {503, gwerr.KindRetryable},
	} {
		e := mapError(&http.Response{StatusCode: tc.status, Header: http.Header{}}, []byte(`{"error":{"code":"x","message":"m"}}`))
		if e == nil || e.Kind != tc.want {
			t.Errorf("status %d: %+v, want kind %q", tc.status, e, tc.want)
		}
	}
}
