package admin_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/pkg/provider"
)

// upstream is a fake OpenAI-compatible server that records what it was sent.
type upstream struct {
	*httptest.Server
	mu    sync.Mutex
	auth  string
	model string
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()
	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body struct{ Model string }
		_ = json.Unmarshal(b, &body)
		u.mu.Lock()
		u.auth, u.model = r.Header.Get("Authorization"), body.Model
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"from-upstream"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) seen() (auth, model string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.auth, u.model
}

// TestE2ECRUDCreatesWorkingKey is the proof of WI-10's "done when": a key made
// only through the admin API authenticates against the real data plane and
// routes to the model created through the same API.
func TestE2ECRUDCreatesWorkingKey(t *testing.T) {
	up := newUpstream(t)
	f := newFx(t)

	published := make(chan struct{}, 64)
	mgr := snapshot.NewManager(f.st, f.cipher, snapshot.Options{OnPublish: func(*snapshot.Snapshot) {
		select {
		case published <- struct{}{}:
		default:
		}
	}})
	if err := mgr.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Stop)
	dp := dataplane.NewHandler(dataplane.Deps{Snapshots: mgr.Holder(), Providers: provider.Default(),
		Options: dataplane.Options{Guard: admin.TestGuard}})

	// waitFor blocks until cond holds for the current snapshot. Every publish
	// signals the channel, so there is neither a poll nor a sleep; the timer is
	// only a guard against a hang.
	waitFor := func(t *testing.T, cond func(*snapshot.Snapshot) bool) {
		t.Helper()
		guard := time.After(10 * time.Second)
		for !cond(mgr.Holder().Current()) {
			select {
			case <-published:
			case <-guard:
				t.Fatal("timed out waiting for a snapshot publish")
			}
		}
	}
	chat := func(key, model string) (int, string) {
		body := `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`
		r := httptest.NewRequestWithContext(t.Context(), "POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		dp.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}

	const credential = "upstream-secret-xyz"
	var providerID, modelID, keyID, key string
	keyLive := func(live bool) func(*snapshot.Snapshot) bool {
		return func(s *snapshot.Snapshot) bool {
			k, ok := s.Key(secrets.HashKey(key))
			return ok && !k.Disabled == live
		}
	}

	steps := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"login", func(t *testing.T) {
			r := f.login(adminEmail, adminPassword, nil, "")
			var lb loginBody
			r.JSON(t, &lb)
			if r.Code != 200 || !strings.HasPrefix(lb.Token, "zws_") || len(r.Header.Values("Set-Cookie")) != 1 {
				t.Fatalf("login = %d %s", r.Code, r.Body)
			}
			f.token = lb.Token
			var me struct{ Email string }
			f.do("GET", apiBase+"/auth/me", nil).JSON(t, &me)
			if me.Email != adminEmail {
				t.Errorf("me = %+v", me)
			}
		}},
		{"create provider", func(t *testing.T) {
			providerID = f.must(f.do("POST", apiBase+"/providers", map[string]any{
				"slug": "fake", "type": "openai-compatible", "base_url": up.URL + "/v1",
				"settings": map[string]any{"auth_mode": "api_key"},
			}), 201)
		}},
		{"create credential", func(t *testing.T) {
			r := f.do("POST", apiBase+"/providers/"+providerID+"/credentials", map[string]any{"label": "e2e", "secret": credential})
			f.must(r, 201)
			if strings.Contains(string(r.Body), credential) {
				t.Errorf("response contains the secret: %s", r.Body)
			}
		}},
		{"create model", func(t *testing.T) {
			r := f.do("POST", apiBase+"/models", map[string]any{"provider_id": providerID, "name": "echo", "upstream_id": "upstream-echo"})
			modelID = f.must(r, 201)
			var m struct{ Slug string }
			r.JSON(t, &m)
			if m.Slug != "fake/echo" {
				t.Errorf("slug = %q", m.Slug)
			}
		}},
		{"create key", func(t *testing.T) {
			r := f.do("POST", apiBase+"/keys", keyBody("e2e"))
			keyID = f.must(r, 201)
			var k struct{ Key string }
			r.JSON(t, &k)
			key = k.Key
			if !strings.HasPrefix(key, "gw-") {
				t.Fatalf("key = %q", key)
			}
			if got := f.do("GET", apiBase+"/keys/"+keyID, nil); strings.Contains(string(got.Body), key) || strings.Contains(string(got.Body), `"key"`) {
				t.Errorf("GET returned the plaintext: %s", got.Body)
			}
		}},
		{"wait for snapshot", func(t *testing.T) { waitFor(t, keyLive(true)) }},
		{"key works on the data plane", func(t *testing.T) {
			code, body := chat(key, "fake/echo")
			if code != 200 || !strings.Contains(body, "from-upstream") {
				t.Fatalf("chat = %d %s", code, body)
			}
			if auth, model := up.seen(); auth != "Bearer "+credential || model != "upstream-echo" {
				t.Errorf("upstream saw auth=%q model=%q", auth, model)
			}
		}},
		{"disable revokes", func(t *testing.T) {
			f.must(f.do("PATCH", apiBase+"/keys/"+keyID, map[string]any{"disabled": true}), 200)
			waitFor(t, keyLive(false))
			if code, _ := chat(key, "fake/echo"); code != 401 {
				t.Errorf("disabled key = %d, want 401", code)
			}
			f.must(f.do("PATCH", apiBase+"/keys/"+keyID, map[string]any{"disabled": false}), 200)
			waitFor(t, keyLive(true))
			if code, _ := chat(key, "fake/echo"); code != 200 {
				t.Errorf("re-enabled key = %d, want 200", code)
			}
		}},
		{"delete revokes", func(t *testing.T) {
			f.must(f.do("DELETE", apiBase+"/keys/"+keyID, nil), 204)
			waitFor(t, func(s *snapshot.Snapshot) bool { _, ok := s.Key(secrets.HashKey(key)); return !ok })
			if code, _ := chat(key, "fake/echo"); code != 401 {
				t.Errorf("deleted key = %d, want 401", code)
			}
		}},
		{"delete model", func(t *testing.T) {
			keyID, key = f.mkKey("e2e-2") // the first key is gone; make another to call with
			waitFor(t, keyLive(true))
			f.must(f.do("DELETE", apiBase+"/models/"+modelID, nil), 204)
			waitFor(t, func(s *snapshot.Snapshot) bool { _, _, ok := s.Model(f.orgID, "fake/echo"); return !ok })
			code, body := chat(key, "fake/echo")
			if code != 404 || !strings.Contains(body, "model_not_found") {
				t.Errorf("deleted model = %d %s, want 404 model_not_found", code, body)
			}
		}},
		{"virtual key is not an admin credential", func(t *testing.T) {
			if got := f.send(req{method: "GET", path: apiBase + "/keys", token: key}); got.Code != 401 {
				t.Errorf("gw- key on the admin API = %d, want 401", got.Code)
			}
		}},
	}
	for _, s := range steps {
		if !t.Run(s.name, s.run) {
			t.FailNow() // later steps depend on earlier ones
		}
	}
}
