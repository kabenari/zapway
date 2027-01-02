package dataplane

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/clientaddr"
)

// wrongKeyEnv is a gateway behind a proxy at 10.0.0.1, with no real sleeping.
func wrongKeyEnv(t *testing.T) (*env, func(remote, forwarded, token string) *httptest.ResponseRecorder, *int) {
	t.Helper()
	proxies, err := clientaddr.Parse("10.0.0.1")
	must(t, err)
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","model":"up-gpt","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}), envOpts{opts: Options{Proxies: proxies}})
	g := New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Admitter: e.adm,
		Logger: slog.New(slog.DiscardHandler), Options: Options{Proxies: proxies}})
	slowed := 0
	g.WrongKeys().sleep = func(context.Context, time.Duration) { slowed++ }
	send := func(remote, forwarded, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), "POST", "/v1/chat/completions",
			strings.NewReader(`{"model":"mock/gpt-test","messages":[{"role":"user","content":"hi"}]}`))
		r.RemoteAddr = remote
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
		}
		rec := httptest.NewRecorder()
		g.Handler().ServeHTTP(rec, r)
		return rec
	}
	return e, send, &slowed
}

func TestWrongKeysAreSlowedAndValidKeysAreNot(t *testing.T) {
	e, send, slowed := wrongKeyEnv(t)
	for i := range wrongKeyLimit {
		if r := send("192.0.2.1:1", "", "gw-wrong"); r.Code != 401 {
			t.Fatalf("wrong key %d = %d", i, r.Code)
		}
	}
	r := send("192.0.2.1:1", "", "gw-wrong")
	if r.Code != 429 || r.Header().Get("Retry-After") == "" || *slowed != 1 {
		t.Fatalf("over the limit = %d, slowed %d, %s", r.Code, *slowed, r.Body)
	}
	// A right key from the same address is not touched.
	if r := send("192.0.2.1:1", "", e.token); r.Code != 200 || *slowed != 1 {
		t.Errorf("valid key = %d %s", r.Code, r.Body)
	}
	// Another address starts fresh.
	if r := send("192.0.2.2:1", "", "gw-wrong"); r.Code != 401 {
		t.Errorf("other address = %d", r.Code)
	}
	// An untrusted caller cannot dodge the count by naming another address.
	if r := send("192.0.2.1:1", "198.51.100.1", "gw-wrong"); r.Code != 429 {
		t.Errorf("forged header = %d", r.Code)
	}
}

func TestAllowedSources(t *testing.T) {
	e, _, _ := wrongKeyEnv(t)
	must(t, e.st.SetKeySources(t.Context(), e.keyID, []string{"203.0.113.0/24"}))
	e.rebuild()
	proxies, err := clientaddr.Parse("10.0.0.1")
	must(t, err)
	g := New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Admitter: e.adm,
		Logger: slog.New(slog.DiscardHandler), Options: Options{Proxies: proxies}})
	send := func(remote, forwarded, path string) int {
		method, body := "POST", `{"model":"mock/gpt-test","messages":[{"role":"user","content":"hi"}]}`
		if path == "/v1/models" {
			method, body = "GET", ""
		}
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		r.RemoteAddr = remote
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+e.token)
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
		}
		rec := httptest.NewRecorder()
		g.Handler().ServeHTTP(rec, r)
		if rec.Code == 403 && !strings.Contains(rec.Body.String(), "source_not_allowed") {
			t.Errorf("403 body = %s", rec.Body)
		}
		return rec.Code
	}
	for _, c := range []struct {
		remote, forwarded, path string
		want                    int
	}{
		{"203.0.113.9:1", "", "/v1/chat/completions", 200},
		{"192.0.2.1:1", "", "/v1/chat/completions", 403},
		{"192.0.2.1:1", "", "/v1/models", 403},
		{"192.0.2.1:1", "203.0.113.9", "/v1/chat/completions", 403}, // untrusted header
		{"10.0.0.1:1", "203.0.113.9", "/v1/chat/completions", 200},
		{"10.0.0.1:1", "203.0.113.9, 192.0.2.1", "/v1/chat/completions", 403}, // the proxy's own view wins
	} {
		if got := send(c.remote, c.forwarded, c.path); got != c.want {
			t.Errorf("%s via %q %s = %d, want %d", c.remote, c.forwarded, c.path, got, c.want)
		}
	}
}
