// Package health provides the liveness and readiness probe handlers shared by
// the data and admin planes.
package health

import (
	"net/http"
	"sync/atomic"
)

// Readiness is the process-level "ready to serve" flag. The zero value is not
// ready. It is a single atomic, so probes never block and never touch the
// database.
type Readiness struct{ ready atomic.Bool }

// NewReadiness returns a Readiness that is not ready.
func NewReadiness() *Readiness { return &Readiness{} }

// SetReady sets the readiness state.
func (r *Readiness) SetReady(v bool) { r.ready.Store(v) }

// Ready reports whether the process is ready to serve.
func (r *Readiness) Ready() bool { return r.ready.Load() }

// Healthz always answers 200 {"status":"ok"} while the process can serve HTTP.
func Healthz() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeStatus(w, http.StatusOK, `{"status":"ok"}`)
	})
}

// Readyz answers 200 {"status":"ready"}, or 503 {"status":"not_ready"} when r
// is not ready.
func Readyz(r *Readiness) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if r.Ready() {
			writeStatus(w, http.StatusOK, `{"status":"ready"}`)
			return
		}
		writeStatus(w, http.StatusServiceUnavailable, `{"status":"not_ready"}`)
	})
}

// Register mounts "GET /healthz" and "GET /readyz" on mux. HEAD is implied by
// the Go 1.22 "GET" pattern, and other methods get 405 from the mux.
func Register(mux *http.ServeMux, r *Readiness) {
	mux.Handle("GET /healthz", Healthz())
	mux.Handle("GET /readyz", Readyz(r))
}

func writeStatus(w http.ResponseWriter, code int, body string) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}
