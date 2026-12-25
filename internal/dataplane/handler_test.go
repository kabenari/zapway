package dataplane_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/health"
)

func TestUnknownV1Route404(t *testing.T) {
	h := dataplane.NewHandler(dataplane.Deps{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"code":"not_found"`) {
		t.Errorf("body = %s, want OpenAI error JSON with code not_found", rec.Body)
	}
	if len(rec.Header().Get("x-gw-trace-id")) != 32 {
		t.Errorf("x-gw-trace-id = %q", rec.Header().Get("x-gw-trace-id"))
	}
}

func TestChatWrongMethod405(t *testing.T) {
	h := dataplane.NewHandler(dataplane.Deps{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/chat/completions", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if rec.Header().Get("Allow") != "POST" {
		t.Errorf("Allow = %q, want POST", rec.Header().Get("Allow"))
	}
	if !strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("body = %s, want OpenAI error JSON", rec.Body)
	}
	if len(rec.Header().Get("x-gw-trace-id")) != 32 {
		t.Errorf("x-gw-trace-id = %q", rec.Header().Get("x-gw-trace-id"))
	}
}

func TestHandlerServesProbes(t *testing.T) {
	ready := health.NewReadiness()
	h := dataplane.NewHandler(dataplane.Deps{Ready: ready})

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
