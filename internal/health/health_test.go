package health_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/zapway/zapway/internal/health"
)

func do(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, nil))
	return rec
}

func assertResponse(t *testing.T, rec *httptest.ResponseRecorder, code int, body string) {
	t.Helper()
	if rec.Code != code {
		t.Errorf("status = %d, want %d", rec.Code, code)
	}
	if got := rec.Body.String(); got != body {
		t.Errorf("body = %q, want %q", got, body)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestHealthz(t *testing.T) {
	t.Run("returns 200 with json status ok", func(t *testing.T) {
		assertResponse(t, do(t, health.Healthz(), http.MethodGet, "/healthz"), 200, `{"status":"ok"}`)
	})
	t.Run("ignores readiness state", func(t *testing.T) {
		r := health.NewReadiness()
		mux := http.NewServeMux()
		health.Register(mux, r)
		assertResponse(t, do(t, mux, http.MethodGet, "/healthz"), 200, `{"status":"ok"}`)
		r.SetReady(true)
		assertResponse(t, do(t, mux, http.MethodGet, "/healthz"), 200, `{"status":"ok"}`)
	})
}

func TestReadyz(t *testing.T) {
	r := health.NewReadiness()
	h := health.Readyz(r)

	t.Run("503 before ready", func(t *testing.T) {
		assertResponse(t, do(t, h, http.MethodGet, "/readyz"), 503, `{"status":"not_ready"}`)
	})
	r.SetReady(true)
	t.Run("200 once ready", func(t *testing.T) {
		assertResponse(t, do(t, h, http.MethodGet, "/readyz"), 200, `{"status":"ready"}`)
	})
	r.SetReady(false)
	t.Run("503 again after SetReady(false)", func(t *testing.T) {
		assertResponse(t, do(t, h, http.MethodGet, "/readyz"), 503, `{"status":"not_ready"}`)
	})
}

func TestProbeMethods(t *testing.T) {
	mux := http.NewServeMux()
	r := health.NewReadiness()
	r.SetReady(true)
	health.Register(mux, r)

	t.Run("HEAD is allowed", func(t *testing.T) {
		for _, p := range []string{"/healthz", "/readyz"} {
			if rec := do(t, mux, http.MethodHead, p); rec.Code != http.StatusOK {
				t.Errorf("HEAD %s = %d, want 200", p, rec.Code)
			}
		}
	})
	t.Run("POST is rejected with 405", func(t *testing.T) {
		for _, p := range []string{"/healthz", "/readyz"} {
			if rec := do(t, mux, http.MethodPost, p); rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("POST %s = %d, want 405", p, rec.Code)
			}
		}
	})
}

func TestReadinessZeroValueIsNotReady(t *testing.T) {
	var r health.Readiness
	if r.Ready() {
		t.Error("zero value Readiness reported ready")
	}
	if health.NewReadiness().Ready() {
		t.Error("NewReadiness reported ready")
	}
}

func TestReadinessConcurrentUse(t *testing.T) {
	r := health.NewReadiness()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := range 200 {
				r.SetReady((i+j)%2 == 0)
			}
		}()
		go func() {
			defer wg.Done()
			for range 200 {
				_ = r.Ready()
			}
		}()
	}
	wg.Wait()
}
