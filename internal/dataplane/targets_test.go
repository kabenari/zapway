package dataplane

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

// providerHooks lets a test observe or break the real openai-compatible
// adapter.
type providerHooks struct {
	inits   *atomic.Int32
	initErr error
	chat    func() // runs at the start of Chat
}

type hooked struct {
	provider.Provider
	h providerHooks
}

func (p *hooked) Init(cfg provider.Config, creds provider.CredentialPool) error {
	if p.h.inits != nil {
		p.h.inits.Add(1)
	}
	if p.h.initErr != nil {
		return p.h.initErr
	}
	return p.Provider.Init(cfg, creds)
}

func (p *hooked) Chat(ctx context.Context, req *canonical.ChatRequest) (*canonical.ChatResponse, error) {
	if p.h.chat != nil {
		p.h.chat()
	}
	return p.Provider.Chat(ctx, req)
}

// newRegistry returns a registry whose "openai-compatible" type is the real
// adapter wrapped with hooks.
func newRegistry(t *testing.T, h providerHooks) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	must(t, reg.Register(func() provider.Provider {
		inner, err := provider.Default().New("openai-compatible")
		if err != nil {
			t.Fatal(err)
		}
		return &hooked{Provider: inner, h: h}
	}))
	return reg
}

func provFor(t testing.TB, e *env, slug string) (*snapshot.Snapshot, *snapshot.Provider) {
	t.Helper()
	snap := e.hold.Current()
	p, ok := snap.Provider(e.orgID, slug)
	if !ok {
		t.Fatalf("provider %q not in snapshot", slug)
	}
	return snap, p
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestTargetsReuseAcrossSnapshots(t *testing.T) {
	inits := &atomic.Int32{}
	e, _ := newChatEnv(t, okChat, envOpts{registry: newRegistry(t, providerHooks{inits: inits})})
	srv := e.server()

	for range 2 {
		_ = readAll(t, e.do(srv, chatBody("mock/gpt-test", "")).Body)
	}
	if n := inits.Load(); n != 1 {
		t.Fatalf("Init ran %d times for repeated requests, want 1", n)
	}
	e.rebuild() // an unrelated rebuild: new version, new row pointers, same content
	_ = readAll(t, e.do(srv, chatBody("mock/gpt-test", "")).Body)
	if n := inits.Load(); n != 1 {
		t.Errorf("Init ran %d times after a snapshot rebuild, want 1", n)
	}

	// The transport value survives the rebuild too.
	ts := newTargets(e.reg, Options{}.withDefaults(), discard())
	s1, p1 := provFor(t, e, "mock")
	t1 := ts.get(s1, p1)
	e.rebuild()
	s2, p2 := provFor(t, e, "mock")
	if p1 == p2 {
		t.Fatal("test bug: rebuilt snapshot reuses row pointers")
	}
	t2 := ts.get(s2, p2)
	if t1 != t2 || t1.tr != t2.tr {
		t.Error("target and transport were not reused across snapshots")
	}
}

func TestTargetsRebuildOnChange(t *testing.T) {
	ctx := t.Context()
	tests := []struct {
		name   string
		change func(t *testing.T, e *env)
	}{
		{"changed base URL", func(t *testing.T, e *env) {
			p, err := e.st.GetProvider(ctx, e.mockProvID)
			must(t, err)
			p.BaseURL += "/other"
			_, err = e.st.UpdateProvider(ctx, p)
			must(t, err)
		}},
		{"new credential", func(t *testing.T, e *env) {
			id := store.NewID(store.PrefixCredential)
			ct, err := e.dec.Encrypt(secrets.NewSecret("sk-test-second"), secrets.CredentialAAD(id))
			must(t, err)
			_, err = e.st.CreateCredential(ctx, store.ProviderCredential{ID: id, ProviderID: e.mockProvID, Label: "second", Ciphertext: ct, KeyVersion: e.dec.KeyVersion(), Weight: 1, Enabled: true})
			must(t, err)
		}},
		{"rotated secret", func(t *testing.T, e *env) {
			creds, err := e.st.ListCredentials(ctx, e.mockProvID)
			must(t, err)
			c := creds[0]
			c.Ciphertext, err = e.dec.Encrypt(secrets.NewSecret("sk-test-rotated"), secrets.CredentialAAD(c.ID))
			must(t, err)
			_, err = e.st.UpdateCredential(ctx, c)
			must(t, err)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _ := newChatEnv(t, okChat, envOpts{})
			ts := newTargets(e.reg, Options{}.withDefaults(), discard())
			s1, p1 := provFor(t, e, "mock")
			t1 := ts.get(s1, p1)
			tt.change(t, e)
			e.rebuild()
			s2, p2 := provFor(t, e, "mock")
			t2 := ts.get(s2, p2)
			if t1 == t2 || t1.tr == t2.tr {
				t.Fatal("a changed provider reused the old target")
			}
			if t1.fp == t2.fp {
				t.Error("fingerprint did not change")
			}
			if t2.initErr != nil {
				t.Errorf("rebuilt target failed: %v", t2.initErr)
			}
		})
	}
}

func TestTargetsInitFailureCached(t *testing.T) {
	t.Run("failing Init", func(t *testing.T) {
		inits := &atomic.Int32{}
		reg := newRegistry(t, providerHooks{inits: inits, initErr: errors.New("init boom")})
		e, up := newChatEnv(t, okChat, envOpts{registry: reg})
		srv := e.server()
		for range 2 {
			resp := e.do(srv, chatBody("mock/gpt-test", ""))
			body := readAll(t, resp.Body)
			if resp.StatusCode != 502 || errCode(t, body) != "provider_misconfigured" {
				t.Fatalf("status = %d body = %s, want 502 provider_misconfigured", resp.StatusCode, body)
			}
			if strings.Contains(body, "init boom") {
				t.Error("init error text leaked to the client")
			}
		}
		if n := inits.Load(); n != 1 {
			t.Errorf("Init ran %d times, want 1 (failure is cached)", n)
		}
		if up.calls.Load() != 0 {
			t.Error("upstream contacted despite init failure")
		}
	})
	t.Run("unknown provider type", func(t *testing.T) {
		e, _ := newChatEnv(t, okChat, envOpts{registry: provider.NewRegistry()}) // empty registry
		srv := e.server()
		resp := e.do(srv, chatBody("mock/gpt-test", ""))
		body := readAll(t, resp.Body)
		if resp.StatusCode != 502 || errCode(t, body) != "provider_misconfigured" {
			t.Errorf("status = %d body = %s, want 502 provider_misconfigured", resp.StatusCode, body)
		}
	})
}

func TestTargetsAuthMode(t *testing.T) {
	m, ok := provider.Default().Manifest("openai-compatible")
	if !ok {
		t.Fatal("openai-compatible not registered")
	}
	tests := []struct {
		name         string
		settings     string
		creds        int
		wantMode     string
		wantSettings string // "" means nil
	}{
		{name: "explicit auth_mode is stripped and used", settings: `{"auth_mode":"none","stream_usage":false}`, creds: 1, wantMode: "none", wantSettings: `{"stream_usage":false}`},
		{name: "no credentials and a none mode selects none", wantMode: "none"},
		{name: "credentials and no auth_mode gets the first mode", creds: 1, wantMode: ""},
		{name: "auth_mode only leaves no settings", settings: `{"auth_mode":"api_key"}`, wantMode: "api_key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &snapshot.Provider{ID: "p", Slug: "s", Type: "openai-compatible", BaseURL: "http://x"}
			if tt.settings != "" {
				p.Settings = json.RawMessage(tt.settings)
			}
			for range tt.creds {
				p.Credentials = append(p.Credentials, snapshot.Credential{ID: "c", Secret: secrets.NewSecret("x"), Weight: 1})
			}
			cfg, err := buildConfig(p, m)
			must(t, err)
			if cfg.AuthMode != tt.wantMode {
				t.Errorf("AuthMode = %q, want %q", cfg.AuthMode, tt.wantMode)
			}
			if string(cfg.Settings) != tt.wantSettings {
				t.Errorf("Settings = %q, want %q", cfg.Settings, tt.wantSettings)
			}
		})
	}
}

func TestTargetsTransportTuning(t *testing.T) {
	ts := newTargets(provider.Default(), Options{RequestTimeout: 7e9, ConnectTimeout: 3e9, MaxIdleConnsPerHost: 5}, discard())
	tr := ts.transport()
	if !tr.ForceAttemptHTTP2 || tr.TLSHandshakeTimeout != 3e9 || tr.ResponseHeaderTimeout != 0 ||
		tr.MaxIdleConnsPerHost != 5 || tr.MaxIdleConns != 20 {
		t.Errorf("transport not tuned from options: %+v", tr)
	}
	var _ http.RoundTripper = tr
}

// coolKeyA sends requests until key-a is rate-limited, so its pool cooldown runs.
func coolKeyA(t *testing.T, pe *poolEnv, srv *httptest.Server) {
	t.Helper()
	pe.ku.set(pe.ku.limited, secretA, true)
	for range 2 {
		if _, _, secret := pe.call(srv); secret == secretA {
			return
		}
	}
	t.Fatal("no request reached key-a")
}

func TestTargetsPoolSurvivesUnrelatedSnapshotRebuild(t *testing.T) {
	pe := newPoolEnv(t, secretA, 1, secretB, 1)
	srv := pe.server()
	coolKeyA(t, pe, srv)
	aBefore := count(pe.seen(), secretA)

	pe.setPolicy(store.ScopeOrg, pe.orgID, `{"budget_enforcement":"strict"}`) // a new snapshot; the provider is unchanged

	for i := range 10 {
		if status, body, secret := pe.call(srv); status != 200 || secret != secretB {
			t.Fatalf("request %d after rebuild: status %d secret %q body %s, want 200 on key-b", i, status, secret, body)
		}
	}
	if count(pe.seen(), secretA) != aBefore {
		t.Fatal("cooldown state was lost on an unrelated snapshot rebuild")
	}
}

func TestTargetsPoolResetsOnCredentialChange(t *testing.T) {
	pe := newPoolEnv(t, secretA, 1, secretB, 1)
	srv := pe.server()
	coolKeyA(t, pe, srv)
	aBefore := count(pe.seen(), secretA)

	_, p := provFor(t, pe.env, "pool")
	creds, err := pe.st.ListCredentials(t.Context(), p.ID)
	must(t, err)
	for _, c := range creds {
		if c.ID == pe.ids[secretB] {
			c.Weight = 2
			_, err = pe.st.UpdateCredential(t.Context(), c)
			must(t, err)
		}
	}
	pe.rebuild()

	// Weights are now 1 and 2 and the pool is fresh, so key-a is eligible at once.
	for range 3 {
		pe.call(srv)
	}
	if count(pe.seen(), secretA) == aBefore {
		t.Fatal("key-a is still cooling after a credential change rebuilt the target")
	}
}
