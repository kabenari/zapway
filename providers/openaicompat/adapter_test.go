package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

const testSecret = "unit-test-credential-value" //nolint:gosec // G101 false positive: a fixed test marker, not a credential

func pool() provider.CredentialPool {
	return provider.StaticPool(provider.Credential{ID: "c1", Secret: secrets.NewSecret(testSecret)})
}

// newTestAdapter builds the generic adapter against base.
func newTestAdapter(t *testing.T, base, mode, settingsJSON string, p provider.CredentialPool) *Adapter {
	t.Helper()
	a := New(Options{Manifest: genericManifest()})
	cfg := provider.Config{Slug: "t", BaseURL: base, AuthMode: mode}
	if settingsJSON != "" {
		cfg.Settings = json.RawMessage(settingsJSON)
	}
	if err := a.Init(cfg, p); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return a
}

func userReq(text string) *canonical.ChatRequest {
	return &canonical.ChatRequest{Model: "m", Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent(text)}}}
}

const okBody = `{"id":"x","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`

func jsonServer(t *testing.T, status int, body string, hook func(*http.Request, []byte)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if hook != nil {
			hook(r, b)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestInitRejects(t *testing.T) {
	tests := []struct {
		name     string
		base     string
		mode     string
		settings string
	}{
		{"empty base url when required", "", "", ""},
		{"relative url", "/v1", "", ""},
		{"non-http scheme", "ftp://host/v1", "", ""},
		{"userinfo in url", "http://u:p@host/v1", "", ""},
		{"query in url", "http://host/v1?x=1", "", ""},
		{"fragment in url", "http://host/v1#f", "", ""},
		{"unknown auth mode", "http://host/v1", "oauth", ""},
		{"unknown setting key", "http://host/v1", "", `{"nope":"x"}`},
		{"secret field name in settings", "http://host/v1", "", `{"api_key":"abc"}`},
		{"select value not in options", "http://host/v1", "", `{"max_tokens_param":"max_stuff"}`},
		{"non-bool stream_usage", "http://host/v1", "", `{"stream_usage":"yes"}`},
		{"settings not an object", "http://host/v1", "", `[1]`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := New(Options{Manifest: genericManifest()})
			cfg := provider.Config{BaseURL: tc.base, AuthMode: tc.mode}
			if tc.settings != "" {
				cfg.Settings = json.RawMessage(tc.settings)
			}
			err := a.Init(cfg, pool())
			if !errors.Is(err, provider.ErrInvalidConfig) {
				t.Fatalf("Init error = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

func TestInitDefaultsAndMakesNoNetworkCall(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()

	m := genericManifest()
	m.DefaultBaseURL = srv.URL + "/v1/"
	a := New(Options{Manifest: m})
	if err := a.Init(provider.Config{}, pool()); err != nil {
		t.Fatal(err)
	}
	if a.baseURL != srv.URL+"/v1" {
		t.Errorf("baseURL = %q, want the default with the trailing slash trimmed", a.baseURL)
	}
	if hits.Load() != 0 {
		t.Errorf("Init made %d network calls", hits.Load())
	}
}

func TestSendHeaders(t *testing.T) {
	run := func(t *testing.T, mode, settingsJSON string, call func(*Adapter) error) http.Header {
		t.Helper()
		var mu sync.Mutex
		var seen http.Header
		srv := jsonServer(t, 200, okBody, func(r *http.Request, _ []byte) { mu.Lock(); seen = r.Header.Clone(); mu.Unlock() })
		a := newTestAdapter(t, srv.URL, mode, settingsJSON, pool())
		if err := call(a); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		return seen
	}
	chat := func(a *Adapter) error { _, err := a.Chat(t.Context(), userReq("hi")); return err }

	t.Run("bearer in api_key mode", func(t *testing.T) {
		h := run(t, "api_key", "", chat)
		if h.Get("Authorization") != "Bearer "+testSecret {
			t.Errorf("Authorization = %q", h.Get("Authorization"))
		}
		if h.Get("User-Agent") != "zapway" {
			t.Errorf("User-Agent = %q", h.Get("User-Agent"))
		}
	})
	t.Run("no Authorization in none mode", func(t *testing.T) {
		if h := run(t, "none", "", chat); h.Get("Authorization") != "" {
			t.Errorf("Authorization = %q, want none", h.Get("Authorization"))
		}
	})
	t.Run("organization and project only when set", func(t *testing.T) {
		m := genericManifest()
		m.AuthModes[0].Fields = append(m.AuthModes[0].Fields,
			provider.Field{Name: "organization", Type: "string"}, provider.Field{Name: "project", Type: "string"})
		var seen http.Header
		srv := jsonServer(t, 200, okBody, func(r *http.Request, _ []byte) { seen = r.Header.Clone() })
		a := New(Options{Manifest: m})
		if err := a.Init(provider.Config{BaseURL: srv.URL, Settings: json.RawMessage(`{"organization":"o1","project":"p1"}`)}, pool()); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
			t.Fatal(err)
		}
		if seen.Get("OpenAI-Organization") != "o1" || seen.Get("OpenAI-Project") != "p1" {
			t.Errorf("headers = %v", seen)
		}
		if h := run(t, "api_key", "", chat); h.Get("OpenAI-Organization") != "" || h.Get("OpenAI-Project") != "" {
			t.Errorf("unset organization/project were sent: %v", h)
		}
	})
	t.Run("content-type and accept per call", func(t *testing.T) {
		h := run(t, "api_key", "", chat)
		if h.Get("Content-Type") != "application/json" || h.Get("Accept") != "application/json" {
			t.Errorf("chat headers = %v", h)
		}
		var seen http.Header
		srv := jsonServer(t, 200, "data: [DONE]\n\n", func(r *http.Request, _ []byte) { seen = r.Header.Clone() })
		a := newTestAdapter(t, srv.URL, "none", "", nil)
		st, err := a.ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		_ = st.Close()
		if seen.Get("Accept") != "text/event-stream" {
			t.Errorf("stream Accept = %q", seen.Get("Accept"))
		}
	})
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { targetHits.Add(1) }))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/chat/completions", http.StatusTemporaryRedirect)
	}))
	defer redir.Close()

	a := newTestAdapter(t, redir.URL, "api_key", "", pool())
	_, err := a.Chat(t.Context(), userReq("hi"))
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge.Kind != gwerr.KindUpstream || ge.Status != http.StatusTemporaryRedirect {
		t.Fatalf("err = %v, want KindUpstream status 307", err)
	}
	if targetHits.Load() != 0 {
		t.Errorf("redirect target received %d requests", targetHits.Load())
	}
}

func TestChatDecodesResponse(t *testing.T) {
	t.Run("nested usage details flattened", func(t *testing.T) {
		body := `{"id":"x","model":"m","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":64},"completion_tokens_details":{"reasoning_tokens":16}}}`
		resp, err := decodeResponse([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		want := canonical.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CachedTokens: 64, ReasoningTokens: 16}
		if *resp.Usage != want {
			t.Errorf("usage = %+v, want %+v", *resp.Usage, want)
		}
	})
	t.Run("total computed when missing", func(t *testing.T) {
		resp, err := decodeResponse([]byte(`{"id":"x","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":5}}`))
		if err != nil || resp.Usage.TotalTokens != 12 {
			t.Fatalf("usage = %+v err=%v, want total 12", resp.Usage, err)
		}
	})
	t.Run("reasoning_content and reasoning become a thinking block", func(t *testing.T) {
		for _, key := range []string{"reasoning_content", "reasoning"} {
			body := `{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"ans","` + key + `":"because"},"finish_reason":"stop"}]}`
			resp, err := decodeResponse([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			m := resp.Choices[0].Message
			if len(m.Reasoning) != 1 || m.Reasoning[0].Type != "thinking" || m.Reasoning[0].Text != "because" || m.Reasoning[0].Signature != "" {
				t.Errorf("%s: reasoning = %+v", key, m.Reasoning)
			}
			if m.Extra != nil || m.Content.Text() != "ans" {
				t.Errorf("%s: extra=%v content=%q", key, m.Extra, m.Content.Text())
			}
		}
	})
	t.Run("empty object, tool type and legacy finish filled", func(t *testing.T) {
		body := `{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"function_call"}]}`
		resp, err := decodeResponse([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		c := resp.Choices[0]
		if resp.Object != "chat.completion" || c.Message.ToolCalls[0].Type != "function" || c.FinishReason != canonical.FinishToolCalls {
			t.Errorf("object=%q type=%q finish=%q", resp.Object, c.Message.ToolCalls[0].Type, c.FinishReason)
		}
	})
	t.Run("unknown fields kept in Extra", func(t *testing.T) {
		resp, err := decodeResponse([]byte(`{"id":"x","choices":[],"service_tier":"default"}`))
		if err != nil || string(resp.Extra["service_tier"]) != `"default"` {
			t.Fatalf("extra = %v err=%v", resp.Extra, err)
		}
	})
}

func TestChatBodyLimits(t *testing.T) {
	t.Run("oversized success body is upstream", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"id":"`)
			chunk := strings.Repeat("a", 1<<20)
			for range 33 {
				_, _ = io.WriteString(w, chunk)
			}
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, "none", "", nil)
		_, err := a.Chat(t.Context(), userReq("hi"))
		if gwerr.KindOf(err) != gwerr.KindUpstream {
			t.Fatalf("err = %v, want KindUpstream", err)
		}
	})
	t.Run("large error body is bounded", func(t *testing.T) {
		var sent atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			msg := strings.Repeat("m", 1<<20)
			n, _ := io.WriteString(w, `{"error":{"message":"`+msg+`"}}`)
			sent.Store(int64(n))
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, "none", "", nil)
		_, err := a.Chat(t.Context(), userReq("hi"))
		var ge *gwerr.Error
		if !errors.As(err, &ge) {
			t.Fatalf("err = %v", err)
		}
		// 64 KiB of an unterminated JSON string cannot be parsed: the message is the fixed text.
		if len(ge.Message) > gwerr.MaxMessageLen {
			t.Errorf("message length %d exceeds MaxMessageLen", len(ge.Message))
		}
	})
}

func TestChatDecodeFailureIsUpstream(t *testing.T) {
	for name, body := range map[string]string{"not json": "<html>", "wrong shape": `[1,2]`, "empty object": `{}`} {
		t.Run(name, func(t *testing.T) {
			srv := jsonServer(t, 200, body, nil)
			a := newTestAdapter(t, srv.URL, "none", "", nil)
			_, err := a.Chat(t.Context(), userReq("hi"))
			if gwerr.KindOf(err) != gwerr.KindUpstream {
				t.Fatalf("err = %v, want KindUpstream", err)
			}
		})
	}
}

func TestChatCancelIsNotAProviderError(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // reading the body lets the server notice the client going away
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	a := newTestAdapter(t, srv.URL, "none", "", nil)
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-started; cancel() }()
	_, err := a.Chat(ctx, userReq("hi"))
	var ge *gwerr.Error
	if !errors.Is(err, context.Canceled) || errors.As(err, &ge) {
		t.Fatalf("err = %#v, want a bare context.Canceled", err)
	}
}

func TestNoCredentialIsAuthError(t *testing.T) {
	srv := jsonServer(t, 200, okBody, nil)
	a := newTestAdapter(t, srv.URL, "api_key", "", provider.StaticPool())
	_, err := a.Chat(t.Context(), userReq("hi"))
	if gwerr.KindOf(err) != gwerr.KindAuth {
		t.Fatalf("err = %v, want KindAuth", err)
	}
}

type recordingPool struct {
	provider.CredentialPool
	mu      sync.Mutex
	reports []error
}

func (p *recordingPool) Report(_ string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reports = append(p.reports, err)
}

func (p *recordingPool) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.reports)
}

func TestCredentialReport(t *testing.T) {
	sse := "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"}}]}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			_, _ = io.WriteString(w, `{"data":[]}`)
		case strings.Contains(r.Header.Get("Accept"), "event-stream"):
			if r.Header.Get("X-Fail") != "" {
				w.WriteHeader(500)
				return
			}
			_, _ = io.WriteString(w, sse) // ends without finish: a mid-stream error on the second read
		default:
			_, _ = io.WriteString(w, okBody)
		}
	}))
	defer srv.Close()
	rp := &recordingPool{CredentialPool: pool()}
	a := newTestAdapter(t, srv.URL, "api_key", "", rp)

	if _, err := a.Chat(t.Context(), userReq("hi")); err != nil || rp.count() != 1 {
		t.Fatalf("Chat: err=%v reports=%d, want 1", err, rp.count())
	}
	st, err := a.ChatStream(t.Context(), userReq("hi"))
	if err != nil || rp.count() != 2 {
		t.Fatalf("ChatStream: err=%v reports=%d, want 2", err, rp.count())
	}
	for {
		if _, err := st.Next(t.Context()); err != nil {
			if gwerr.KindOf(err) != gwerr.KindRetryable {
				t.Fatalf("mid-stream err = %v", err)
			}
			break
		}
	}
	_ = st.Close()
	if rp.count() != 2 {
		t.Errorf("mid-stream error was reported: %d reports", rp.count())
	}
	if _, err := a.ListModels(t.Context()); err != nil || rp.count() != 2 {
		t.Errorf("ListModels reported: err=%v reports=%d", err, rp.count())
	}
}

func TestListModels(t *testing.T) {
	t.Run("ids and max_model_len mapped", func(t *testing.T) {
		srv := jsonServer(t, 200, `{"data":[{"id":"a","max_model_len":4096},{"id":"b"}]}`, nil)
		a := newTestAdapter(t, srv.URL, "none", "", nil)
		got, err := a.ListModels(t.Context())
		if err != nil || len(got) != 2 || got[0].ID != "a" || got[0].ContextWindow != 4096 || got[1].DisplayName != "b" || got[1].Capabilities != nil {
			t.Fatalf("got %+v err=%v", got, err)
		}
	})
	t.Run("404 is ErrNotSupported", func(t *testing.T) {
		srv := jsonServer(t, 404, `{}`, nil)
		a := newTestAdapter(t, srv.URL, "none", "", nil)
		if _, err := a.ListModels(t.Context()); !errors.Is(err, provider.ErrNotSupported) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("401 is KindAuth", func(t *testing.T) {
		srv := jsonServer(t, 401, `{"error":{"message":"no","code":"invalid_api_key"}}`, nil)
		a := newTestAdapter(t, srv.URL, "none", "", nil)
		if _, err := a.ListModels(t.Context()); gwerr.KindOf(err) != gwerr.KindAuth {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestChatReturnsUntypedNilOnSuccess(t *testing.T) {
	srv := jsonServer(t, 200, okBody, nil)
	a := newTestAdapter(t, srv.URL, "none", "", nil)
	resp, err := a.Chat(t.Context(), userReq("hi"))
	if err != nil || resp == nil {
		t.Fatalf("resp=%v err=%#v", resp, err)
	}
}
