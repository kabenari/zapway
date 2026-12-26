package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

func TestAPIResponsesSendNosniff(t *testing.T) {
	t.Parallel()
	// The requests below are answered before any store call.
	h := NewHandler(Deps{Store: struct{ store.Store }{}})
	for _, path := range []string{"/api/v1/openapi.yaml", "/api/v1/keys", "/api/v1/nope"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s (%d): X-Content-Type-Options = %q, want nosniff", path, rec.Code, got)
		}
	}
}
