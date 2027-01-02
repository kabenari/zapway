package dataplane

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func TestPausedKeyAndEmergencyStop(t *testing.T) {
	calls := 0
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","model":"up-gpt","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}), envOpts{})
	g := New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Admitter: e.adm})
	send := func(path string) (int, string) {
		method, body := "POST", `{"model":"mock/gpt-test","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`
		if path == "/v1/models" {
			method, body = "GET", ""
		}
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		r.RemoteAddr = "203.0.113.77:1"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+e.token)
		rec := httptest.NewRecorder()
		g.Handler().ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
	expect := func(code int, mark string) {
		t.Helper()
		for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/models"} {
			if got, body := send(path); got != code || !strings.Contains(body, mark) {
				t.Errorf("%s = %d %s, want %d %s", path, got, body, code, mark)
			}
		}
	}

	expect(200, "")
	if n := g.Addresses().Drain(); len(n) != 0 {
		t.Errorf("networks noted with auto-protect off: %+v", n)
	}
	must(t, e.st.SetProtectMode(t.Context(), store.ProtectOn))
	e.rebuild()
	expect(200, "")
	if n := g.Addresses().Drain(); len(n) != 1 || n[0].Network != "203.0.113.0/24" || n[0].KeyID != e.keyID {
		t.Errorf("networks = %+v", n)
	}

	ok, err := e.st.PauseKey(t.Context(), e.keyID, "test", time.Now())
	must(t, err)
	if !ok {
		t.Fatal("not paused")
	}
	e.rebuild()
	before := calls
	expect(403, "paused")
	if _, ok := g.BeginTool(e.keyID, ""); ok == nil {
		t.Error("a paused key used a tool")
	}
	_, err = e.st.ResumeKey(t.Context(), e.keyID, time.Now())
	must(t, err)

	must(t, e.st.SetTrafficStopped(t.Context(), time.Now()))
	e.rebuild()
	expect(503, "stopped")
	if calls != before {
		t.Errorf("%d calls reached the provider", calls-before)
	}
	_, err = g.RunPlayground(t.Context(), httptest.NewRecorder(), e.playgroundRequest(e.keyID, "", "mock/gpt-test"))
	if err == nil || !strings.Contains(err.Error(), "traffic_stopped") {
		t.Errorf("playground while stopped = %v", err)
	}
	must(t, e.st.SetTrafficStopped(t.Context(), time.Time{}))
	e.rebuild()
	expect(200, "")
}
