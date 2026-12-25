package admin_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/health"
)

func TestHandlerServesProbes(t *testing.T) {
	ready := health.NewReadiness()
	h := admin.NewHandler(admin.Deps{Ready: ready})

	get := func(method, path string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, nil))
		return rec.Code
	}

	tests := []struct {
		name   string
		ready  bool
		method string
		path   string
		want   int
	}{
		{"healthz is ok while not ready", false, http.MethodGet, "/healthz", 200},
		{"readyz is 503 while not ready", false, http.MethodGet, "/readyz", 503},
		{"readyz is 200 once ready", true, http.MethodGet, "/readyz", 200},
		{"unknown path is 404", true, http.MethodGet, "/nope", 404},
		{"POST healthz is 405", true, http.MethodPost, "/healthz", 405},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ready.SetReady(tt.ready)
			if got := get(tt.method, tt.path); got != tt.want {
				t.Errorf("%s %s = %d, want %d", tt.method, tt.path, got, tt.want)
			}
		})
	}
}
