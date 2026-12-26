package dataplane_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zapway/zapway/internal/dataplane"
)

func TestDuplicateAuthorizationRefused(t *testing.T) {
	h := dataplane.NewHandler(dataplane.Deps{})
	for _, path := range []string{"/v1/models", "/v1/chat/completions"} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		r.Header.Add("Authorization", "Bearer gw-one")
		r.Header.Add("Authorization", "Bearer gw-two")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", path, w.Code)
		}
	}
}
