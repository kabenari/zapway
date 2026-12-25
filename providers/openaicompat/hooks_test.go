package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

const sseOK = "data: {\"id\":\"x\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"

// hookServer records the URI and headers of every request.
type hookServer struct {
	*httptest.Server
	mu   sync.Mutex
	uris []string
	hdrs []http.Header
}

func newHookServer(t *testing.T) *hookServer {
	t.Helper()
	hs := &hookServer{}
	hs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hs.mu.Lock()
		hs.uris = append(hs.uris, r.URL.RequestURI())
		hs.hdrs = append(hs.hdrs, r.Header.Clone())
		hs.mu.Unlock()
		if r.Header.Get("Accept") == "text/event-stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseOK))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(okBody))
	}))
	t.Cleanup(hs.Close)
	return hs
}

func (hs *hookServer) last() (string, http.Header) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return hs.uris[len(hs.uris)-1], hs.hdrs[len(hs.hdrs)-1]
}

func hookAdapter(t *testing.T, base string, o Options) *Adapter {
	t.Helper()
	o.Manifest = genericManifest()
	a := New(o)
	if err := a.Init(provider.Config{Slug: "t", BaseURL: base}, pool()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return a
}

func TestChatPathHookReplacesPath(t *testing.T) {
	hs := newHookServer(t)
	var mu sync.Mutex
	var models []string
	a := hookAdapter(t, hs.URL, Options{ChatPath: func(model string) string {
		mu.Lock()
		models = append(models, model)
		mu.Unlock()
		return "/deployments/" + model + "/chat?v=1"
	}})

	if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if uri, _ := hs.last(); uri != "/deployments/m/chat?v=1" {
		t.Errorf("Chat uri = %q", uri)
	}
	st, err := a.ChatStream(t.Context(), userReq("hi"))
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	_ = st.Close()
	if uri, _ := hs.last(); uri != "/deployments/m/chat?v=1" {
		t.Errorf("ChatStream uri = %q", uri)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(models) != 2 || models[0] != "m" || models[1] != "m" {
		t.Errorf("hook models = %v, want [m m]", models)
	}
}

func TestAuthorizeHookReplacesBearer(t *testing.T) {
	hs := newHookServer(t)
	var got provider.Credential
	a := hookAdapter(t, hs.URL, Options{Authorize: func(_ context.Context, h http.Header, cred provider.Credential) error {
		got = cred
		h.Set("X-Custom-Auth", "token-from-hook")
		return nil
	}})
	if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	_, h := hs.last()
	if v := h.Get("Authorization"); v != "" {
		t.Errorf("Authorization = %q, want none", v)
	}
	if v := h.Get("X-Custom-Auth"); v != "token-from-hook" {
		t.Errorf("X-Custom-Auth = %q", v)
	}
	if got.ID != "c1" || got.Secret.Reveal() != testSecret {
		t.Errorf("hook got credential id %q, want the picked one", got.ID)
	}
}

func TestAuthorizeHookErrorClassification(t *testing.T) {
	quota := gwerr.New(gwerr.KindQuota, 0, "throttled", "throttled")
	tests := []struct {
		name     string
		hookErr  error
		cancel   bool
		wantKind gwerr.Kind
		wantCtx  bool
	}{
		{name: "gwerr passes through", hookErr: quota, wantKind: gwerr.KindQuota},
		{name: "wrapped gwerr passes through", hookErr: errors.Join(errors.New("ctx"), quota), wantKind: gwerr.KindQuota},
		{name: "context error is unclassified", hookErr: context.Canceled, cancel: true, wantCtx: true},
		{name: "deadline error is unclassified", hookErr: context.DeadlineExceeded, wantCtx: true},
		{name: "anything else is upstream", hookErr: errors.New("boom"), wantKind: gwerr.KindUpstream},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hs := newHookServer(t)
			a := hookAdapter(t, hs.URL, Options{Authorize: func(context.Context, http.Header, provider.Credential) error { return tc.hookErr }})
			ctx := t.Context()
			if tc.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			_, err := a.Chat(ctx, userReq("hi"))
			if err == nil {
				t.Fatal("want an error")
			}
			var ge *gwerr.Error
			isGw := errors.As(err, &ge)
			if tc.wantCtx {
				if isGw {
					t.Errorf("got classified error %v, want a context error", err)
				}
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("err = %v, want a context error", err)
				}
				return
			}
			if !isGw || ge.Kind != tc.wantKind {
				t.Errorf("err = %v, want kind %v", err, tc.wantKind)
			}
			hs.mu.Lock()
			n := len(hs.uris)
			hs.mu.Unlock()
			if n != 0 {
				t.Errorf("upstream saw %d requests after an authorize failure", n)
			}
		})
	}
}

func TestNilHooksKeepDefaults(t *testing.T) {
	hs := newHookServer(t)
	a := newTestAdapter(t, hs.URL, "", "", pool())
	if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	uri, h := hs.last()
	if uri != "/chat/completions" {
		t.Errorf("uri = %q", uri)
	}
	if v := h.Get("Authorization"); v != "Bearer "+testSecret {
		t.Errorf("Authorization = %q", v)
	}
}

func TestAuthorizeHookWithoutSecretField(t *testing.T) {
	// A mode with no secret field never calls Pick; the hook gets a zero credential.
	m := genericManifest()
	m.AuthModes = append(m.AuthModes, provider.AuthMode{ID: "none", Name: "No auth"})
	hs := newHookServer(t)
	var got provider.Credential
	a := New(Options{Manifest: m, Authorize: func(_ context.Context, h http.Header, cred provider.Credential) error {
		got = cred
		h.Set("X-Ambient", "yes")
		return nil
	}})
	if err := a.Init(provider.Config{BaseURL: hs.URL, AuthMode: "none", Settings: json.RawMessage(`{}`)}, provider.StaticPool()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got.ID != "" {
		t.Errorf("credential id = %q, want zero", got.ID)
	}
	if _, h := hs.last(); h.Get("X-Ambient") != "yes" {
		t.Error("hook header missing")
	}
}
