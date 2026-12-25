package admin

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPanicRecovered(t *testing.T) {
	var logs bytes.Buffer
	a := &api{log: slog.New(slog.NewTextHandler(&logs, nil)), now: time.Now}
	h := a.chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom: secret-detail") }))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/api/v1/x", nil))

	if rec.Code != 500 || !strings.Contains(rec.Body.String(), `"code":"internal_error"`) {
		t.Fatalf("= %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "boom") || strings.Contains(rec.Body.String(), "goroutine") {
		t.Errorf("body leaks panic detail: %s", rec.Body)
	}
	if rec.Header().Get(headerTraceID) == "" || !strings.Contains(logs.String(), "boom") {
		t.Errorf("trace header = %q, log = %s", rec.Header().Get(headerTraceID), logs.String())
	}
}
