package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// newAdapter builds an Adapter from cfg, failing the test when Init does.
func newAdapter(t *testing.T, cfg provider.Config, p provider.CredentialPool) *Adapter {
	t.Helper()
	a, ok := New().(*Adapter)
	if !ok {
		t.Fatal("New did not return *Adapter")
	}
	if err := a.Init(cfg, p); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return a
}

// newTestAdapter builds the adapter against base with optional settings JSON.
func newTestAdapter(t *testing.T, base, settingsJSON string, p provider.CredentialPool) *Adapter {
	t.Helper()
	cfg := provider.Config{Slug: "t", BaseURL: base}
	if settingsJSON != "" {
		cfg.Settings = json.RawMessage(settingsJSON)
	}
	return newAdapter(t, cfg, p)
}

func userReq(text string) *canonical.ChatRequest {
	return &canonical.ChatRequest{Model: "claude-test", Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent(text)}}}
}

const okBody = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`

// jsonServer replies with status and body to every request. hook, when set,
// sees each request and its body first.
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

// recordingPool wraps a pool and records every Report call.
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

func (p *recordingPool) snapshot() []error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]error(nil), p.reports...)
}

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestRequestHeadersAndPath(t *testing.T) {
	var mu sync.Mutex
	var seen http.Header
	var path, method string
	srv := jsonServer(t, 200, okBody, func(r *http.Request, _ []byte) {
		mu.Lock()
		defer mu.Unlock()
		seen, path, method = r.Header.Clone(), r.URL.Path, r.Method
	})

	t.Run("chat", func(t *testing.T) {
		a := newTestAdapter(t, srv.URL, `{"anthropic_version":"2024-02-02","anthropic_beta":"feat-1,feat-2"}`, pool())
		if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		want := map[string]string{
			"X-Api-Key":         testSecret,
			"Anthropic-Version": "2024-02-02",
			"Anthropic-Beta":    "feat-1,feat-2",
			"Content-Type":      "application/json",
			"Accept":            "application/json",
			"User-Agent":        "zapway",
		}
		for k, v := range want {
			if got := seen.Get(k); got != v {
				t.Errorf("%s = %q, want %q", k, got, v)
			}
		}
		if seen.Get("Authorization") != "" {
			t.Errorf("Authorization header was sent: %q", seen.Get("Authorization"))
		}
		if method != http.MethodPost || path != "/v1/messages" {
			t.Errorf("request = %s %s, want POST /v1/messages", method, path)
		}
	})
	t.Run("defaults and no beta header", func(t *testing.T) {
		a := newTestAdapter(t, srv.URL, "", pool())
		if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if seen.Get("Anthropic-Version") != "2023-06-01" {
			t.Errorf("Anthropic-Version = %q", seen.Get("Anthropic-Version"))
		}
		if _, ok := seen["Anthropic-Beta"]; ok {
			t.Errorf("Anthropic-Beta sent although unset: %v", seen["Anthropic-Beta"])
		}
	})
	t.Run("stream accepts event-stream", func(t *testing.T) {
		sse := jsonServer(t, 200, streamOK, func(r *http.Request, _ []byte) {
			mu.Lock()
			defer mu.Unlock()
			seen = r.Header.Clone()
		})
		a := newTestAdapter(t, sse.URL, "", pool())
		st, err := a.ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		_ = st.Close()
		mu.Lock()
		defer mu.Unlock()
		if seen.Get("Accept") != "text/event-stream" {
			t.Errorf("Accept = %q", seen.Get("Accept"))
		}
	})
}

func TestNoSecretInOutput(t *testing.T) {
	leaky := "<html>echo of " + testSecret + "</html>"
	// closedURL is a loopback address nothing listens on, for a dial failure.
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()

	tests := []struct {
		name   string
		base   func(t *testing.T) string
		stream bool
	}{
		{"unparseable 500 body echoing the key", func(t *testing.T) string { return jsonServer(t, 500, leaky, nil).URL }, false},
		{"unparseable 401 body echoing the key", func(t *testing.T) string { return jsonServer(t, 401, leaky, nil).URL }, false},
		{"undecodable 200 body echoing the key", func(t *testing.T) string { return jsonServer(t, 200, leaky, nil).URL }, false},
		{"dial failure", func(*testing.T) string { return closedURL }, false},
		{"stream status error echoing the key", func(t *testing.T) string { return jsonServer(t, 502, leaky, nil).URL }, true},
		{"stream undecodable first frame echoing the key", func(t *testing.T) string {
			return jsonServer(t, 200, "data: "+leaky+"\n\n", nil).URL
		}, true},
		{"stream dial failure", func(*testing.T) string { return closedURL }, true},
	}
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdapter(t, provider.Config{Slug: "t", BaseURL: tc.base(t), Logger: logger}, pool())
			var err error
			if tc.stream {
				_, err = a.ChatStream(t.Context(), userReq("hi"))
			} else {
				_, err = a.Chat(t.Context(), userReq("hi"))
			}
			if err == nil {
				t.Fatal("expected an error")
			}
			outputs := []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), fmt.Sprint(err)}
			for cause := err; cause != nil; cause = errors.Unwrap(cause) {
				outputs = append(outputs, cause.Error())
			}
			for _, out := range outputs {
				if strings.Contains(out, testSecret) {
					t.Errorf("credential leaked into error output: %q", out)
				}
			}
			var ge *gwerr.Error
			if errors.As(err, &ge) && strings.Contains(ge.Message, testSecret) {
				t.Errorf("credential leaked into gwerr.Message: %q", ge.Message)
			}
		})
	}
	if strings.Contains(logs.String(), testSecret) {
		t.Errorf("credential leaked into logs:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "upstream error") {
		t.Errorf("expected a debug log line for the failed calls (the log check would be vacuous), got:\n%s", logs.String())
	}
}

func TestListModels(t *testing.T) {
	t.Run("paginates", func(t *testing.T) {
		var mu sync.Mutex
		var queries []url.Values
		var seen http.Header
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			queries = append(queries, r.URL.Query())
			seen = r.Header.Clone()
			mu.Unlock()
			if r.URL.Path != "/v1/models" || r.Method != http.MethodGet {
				t.Errorf("request = %s %s", r.Method, r.URL.Path)
			}
			if r.URL.Query().Get("after_id") == "" {
				_, _ = io.WriteString(w, `{"data":[{"id":"m1","display_name":"Model One","max_input_tokens":200000,"max_tokens":64000},{"id":"m2"}],"has_more":true,"last_id":"m2"}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":[{"id":"m3","display_name":"Model Three"}],"has_more":false,"last_id":"m3"}`)
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, "", pool())
		got, err := a.ListModels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		want := []provider.ModelInfo{
			{ID: "m1", DisplayName: "Model One", ContextWindow: 200000, MaxOutputTokens: 64000},
			{ID: "m2", DisplayName: "m2"},
			{ID: "m3", DisplayName: "Model Three"},
		}
		if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
			t.Errorf("models = %+v, want %+v", got, want)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(queries) != 2 || queries[0].Get("limit") != "1000" || queries[1].Get("after_id") != "m2" || queries[1].Get("limit") != "1000" {
			t.Errorf("queries = %v", queries)
		}
		if seen.Get("X-Api-Key") != testSecret || seen.Get("Anthropic-Version") != "2023-06-01" || seen.Get("Content-Type") != "" {
			t.Errorf("headers = %v", seen)
		}
	})
	t.Run("page cap", func(t *testing.T) {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			i := n.Add(1)
			_, _ = fmt.Fprintf(w, `{"data":[{"id":"m%d"}],"has_more":true,"last_id":"m%d"}`, i, i)
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, "", pool())
		got, err := a.ListModels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if int(n.Load()) != maxModelPages || len(got) != maxModelPages {
			t.Errorf("requests=%d models=%d, want %d of each", n.Load(), len(got), maxModelPages)
		}
	})
	t.Run("has_more without last_id stops", func(t *testing.T) {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n.Add(1)
			_, _ = io.WriteString(w, `{"data":[{"id":"m1"}],"has_more":true}`)
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, "", pool())
		if got, err := a.ListModels(t.Context()); err != nil || len(got) != 1 || n.Load() != 1 {
			t.Fatalf("got=%v err=%v requests=%d", got, err, n.Load())
		}
	})
	t.Run("404 is ErrNotSupported", func(t *testing.T) {
		srv := jsonServer(t, 404, `{"type":"error","error":{"type":"not_found_error","message":"no"}}`, nil)
		a := newTestAdapter(t, srv.URL, "", pool())
		if _, err := a.ListModels(t.Context()); !errors.Is(err, provider.ErrNotSupported) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("405 is ErrNotSupported", func(t *testing.T) {
		srv := jsonServer(t, 405, `{}`, nil)
		a := newTestAdapter(t, srv.URL, "", pool())
		if _, err := a.ListModels(t.Context()); !errors.Is(err, provider.ErrNotSupported) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("401 is auth", func(t *testing.T) {
		srv := jsonServer(t, 401, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`, nil)
		a := newTestAdapter(t, srv.URL, "", pool())
		_, err := a.ListModels(t.Context())
		if gwerr.KindOf(err) != gwerr.KindAuth || errors.Is(err, provider.ErrNotSupported) {
			t.Fatalf("err = %v, want KindAuth", err)
		}
	})
	t.Run("undecodable list is upstream", func(t *testing.T) {
		srv := jsonServer(t, 200, `<html>`, nil)
		a := newTestAdapter(t, srv.URL, "", pool())
		if _, err := a.ListModels(t.Context()); gwerr.KindOf(err) != gwerr.KindUpstream {
			t.Fatalf("err = %v, want KindUpstream", err)
		}
	})
}

func TestCredentialReporting(t *testing.T) {
	t.Run("Chat reports once", func(t *testing.T) {
		tests := []struct {
			name     string
			status   int
			body     string
			wantKind gwerr.Kind // "" for success
		}{
			{"success", 200, okBody, ""},
			{"quota", 429, `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`, gwerr.KindQuota},
			{"auth", 401, `{"type":"error","error":{"type":"authentication_error","message":"bad"}}`, gwerr.KindAuth},
			{"decode failure", 200, `{"nope":1}`, gwerr.KindUpstream},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				srv := jsonServer(t, tc.status, tc.body, nil)
				rp := &recordingPool{CredentialPool: pool()}
				a := newTestAdapter(t, srv.URL, "", rp)
				_, err := a.Chat(t.Context(), userReq("hi"))
				got := rp.snapshot()
				if len(got) != 1 {
					t.Fatalf("reports = %d, want 1", len(got))
				}
				if gwerr.KindOf(got[0]) != tc.wantKind || (got[0] == nil) != (tc.wantKind == "") {
					t.Errorf("reported %v, want kind %q", got[0], tc.wantKind)
				}
				if (err == nil) != (tc.wantKind == "") {
					t.Errorf("Chat error = %v", err)
				}
			})
		}
	})
	t.Run("ChatStream reports once at open and not for mid-stream errors", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// message_start then a mid-stream error frame.
			_, _ = io.WriteString(w, sseFrame("message_start", `{"type":"message_start","message":{"id":"m","model":"x","usage":{"input_tokens":1}}}`))
			_, _ = io.WriteString(w, sseFrame("error", `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`))
		}))
		defer srv.Close()
		rp := &recordingPool{CredentialPool: pool()}
		a := newTestAdapter(t, srv.URL, "", rp)

		st, err := a.ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		if got := rp.snapshot(); len(got) != 1 || got[0] != nil {
			t.Fatalf("after open reports = %v, want one nil", got)
		}
		_, derr := drain(t, st)
		if gwerr.KindOf(derr) != gwerr.KindRetryable {
			t.Fatalf("mid-stream err = %v, want retryable", derr)
		}
		_ = st.Close()
		if got := rp.snapshot(); len(got) != 1 {
			t.Errorf("mid-stream error was reported: %v", got)
		}
	})
	t.Run("ChatStream open failure is reported", func(t *testing.T) {
		srv := jsonServer(t, 529, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`, nil)
		rp := &recordingPool{CredentialPool: pool()}
		a := newTestAdapter(t, srv.URL, "", rp)
		if _, err := a.ChatStream(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindRetryable {
			t.Fatalf("err = %v", err)
		}
		if got := rp.snapshot(); len(got) != 1 || gwerr.KindOf(got[0]) != gwerr.KindRetryable {
			t.Errorf("reports = %v, want one retryable", got)
		}
	})
	t.Run("ChatStream error frame first is reported", func(t *testing.T) {
		srv := jsonServer(t, 200, sseFrame("error", `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`), nil)
		rp := &recordingPool{CredentialPool: pool()}
		a := newTestAdapter(t, srv.URL, "", rp)
		if _, err := a.ChatStream(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindQuota {
			t.Fatalf("err = %v", err)
		}
		if got := rp.snapshot(); len(got) != 1 || gwerr.KindOf(got[0]) != gwerr.KindQuota {
			t.Errorf("reports = %v, want one quota", got)
		}
	})
	t.Run("build failure makes no attempt and no report", func(t *testing.T) {
		var hits atomic.Int32
		srv := jsonServer(t, 200, okBody, func(*http.Request, []byte) { hits.Add(1) })
		rp := &recordingPool{CredentialPool: pool()}
		a := newTestAdapter(t, srv.URL, "", rp)
		req := userReq("hi")
		n := 2
		req.N = &n
		if _, err := a.Chat(t.Context(), req); gwerr.KindOf(err) != gwerr.KindBadRequest {
			t.Fatalf("Chat err = %v", err)
		}
		if _, err := a.ChatStream(t.Context(), req); gwerr.KindOf(err) != gwerr.KindBadRequest {
			t.Fatalf("ChatStream err = %v", err)
		}
		if hits.Load() != 0 || len(rp.snapshot()) != 0 {
			t.Errorf("hits=%d reports=%v, want none", hits.Load(), rp.snapshot())
		}
	})
	t.Run("no credentials is auth", func(t *testing.T) {
		var hits atomic.Int32
		srv := jsonServer(t, 200, okBody, func(*http.Request, []byte) { hits.Add(1) })
		a := newTestAdapter(t, srv.URL, "", provider.StaticPool())
		if _, err := a.Chat(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindAuth {
			t.Errorf("Chat err = %v, want KindAuth", err)
		}
		if _, err := a.ChatStream(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindAuth {
			t.Errorf("ChatStream err = %v, want KindAuth", err)
		}
		if _, err := a.ListModels(t.Context()); gwerr.KindOf(err) != gwerr.KindAuth {
			t.Errorf("ListModels err = %v, want KindAuth", err)
		}
		if hits.Load() != 0 {
			t.Errorf("%d requests were sent without a credential", hits.Load())
		}
	})
	t.Run("cancelled context with no credential is not a provider error", func(t *testing.T) {
		a := newTestAdapter(t, "http://127.0.0.1:9", "", provider.StaticPool())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := a.Chat(ctx, userReq("hi"))
		var ge *gwerr.Error
		if !errors.Is(err, context.Canceled) || errors.As(err, &ge) {
			t.Fatalf("err = %#v, want a bare context.Canceled", err)
		}
	})
}

func TestRedirectNotFollowed(t *testing.T) {
	var targetHits atomic.Int32
	var targetKey atomic.Value
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		targetKey.Store(r.Header.Get("x-api-key"))
	}))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound) //nolint:gosec // G710: the test server redirects on purpose to a loopback target
	}))
	defer redir.Close()

	calls := map[string]func(a *Adapter) error{
		"chat":   func(a *Adapter) error { _, err := a.Chat(t.Context(), userReq("hi")); return err },
		"stream": func(a *Adapter) error { _, err := a.ChatStream(t.Context(), userReq("hi")); return err },
		"models": func(a *Adapter) error { _, err := a.ListModels(t.Context()); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			a := newTestAdapter(t, redir.URL, "", pool())
			err := call(a)
			var ge *gwerr.Error
			if !errors.As(err, &ge) || ge.Kind != gwerr.KindUpstream || ge.Status != http.StatusFound {
				t.Fatalf("err = %v, want KindUpstream status 302", err)
			}
		})
	}
	if targetHits.Load() != 0 {
		t.Errorf("redirect target received %d requests (x-api-key=%v)", targetHits.Load(), targetKey.Load())
	}
}

func TestInitCopiesCallersClient(t *testing.T) {
	// Init copies the client: the caller's own CheckRedirect must stay untouched.
	own := &http.Client{}
	a := newAdapter(t, provider.Config{Slug: "t", HTTPClient: own}, pool())
	if own.CheckRedirect != nil {
		t.Error("Init modified the caller's http.Client")
	}
	if a.client == own || a.client.CheckRedirect == nil {
		t.Error("adapter must use its own copy with CheckRedirect set")
	}
}

func TestChatBodyLimitsAndCancel(t *testing.T) {
	t.Run("oversized success body is upstream", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"id":"`)
			chunk := strings.Repeat("a", 1<<20)
			for range 33 {
				_, _ = io.WriteString(w, chunk)
			}
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, "", pool())
		if _, err := a.Chat(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindUpstream {
			t.Fatalf("err = %v, want KindUpstream", err)
		}
	})
	t.Run("large error body is bounded", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"`+strings.Repeat("m", 1<<20)+`"}}`)
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, "", pool())
		_, err := a.Chat(t.Context(), userReq("hi"))
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindBadRequest || len(ge.Message) > gwerr.MaxMessageLen {
			t.Fatalf("err = %#v", err)
		}
	})
	t.Run("cancel is not a provider error", func(t *testing.T) {
		started := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			close(started)
			<-r.Context().Done()
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, "", pool())
		ctx, cancel := context.WithCancel(t.Context())
		go func() { <-started; cancel() }()
		_, err := a.Chat(ctx, userReq("hi"))
		var ge *gwerr.Error
		if !errors.Is(err, context.Canceled) || errors.As(err, &ge) {
			t.Fatalf("err = %#v, want a bare context.Canceled", err)
		}
	})
	t.Run("success returns an untyped nil error", func(t *testing.T) {
		srv := jsonServer(t, 200, okBody, nil)
		a := newTestAdapter(t, srv.URL, "", pool())
		resp, err := a.Chat(t.Context(), userReq("hi"))
		if err != nil || resp == nil {
			t.Fatalf("resp=%v err=%#v", resp, err)
		}
		if resp.Choices[0].Message.Content.Text() != "hi" || resp.Usage.TotalTokens != 5 {
			t.Errorf("resp = %+v", resp)
		}
	})
}
