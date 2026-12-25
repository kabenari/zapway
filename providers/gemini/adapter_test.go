package gemini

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

func containsSecret(s string) bool { return strings.Contains(s, testSecret) }

func pool() provider.CredentialPool {
	return provider.StaticPool(provider.Credential{ID: "c1", Secret: secrets.NewSecret(testSecret)})
}

// syncBuf is a goroutine-safe log sink.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// newTestAdapterLog builds an adapter against base that logs at debug level to buf (which may be nil).
func newTestAdapterLog(t *testing.T, base, settingsJSON string, p provider.CredentialPool, buf *syncBuf) *Adapter {
	t.Helper()
	a := New().(*Adapter)
	cfg := provider.Config{Slug: "t", BaseURL: base, AuthMode: "api_key"}
	if settingsJSON != "" {
		cfg.Settings = json.RawMessage(settingsJSON)
	}
	if buf != nil {
		cfg.Logger = slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	if err := a.Init(cfg, p); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return a
}

func newTestAdapter(t *testing.T, base string, p provider.CredentialPool) *Adapter {
	t.Helper()
	return newTestAdapterLog(t, base, "", p, nil)
}

func userReq(text string) *canonical.ChatRequest {
	return &canonical.ChatRequest{Model: "gemini-test", Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent(text)}}}
}

const okBody = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5},"modelVersion":"gemini-test-001","responseId":"resp_synthetic_1"}`

// recorded is what the fake server saw for one request.
type recorded struct {
	Method string
	URL    string
	Header http.Header
	Body   []byte
}

func jsonServer(t *testing.T, status int, body string, hook func(recorded)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if hook != nil {
			hook(recorded{Method: r.Method, URL: r.URL.String(), Header: r.Header.Clone(), Body: b})
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestChatRequestShape(t *testing.T) {
	var mu sync.Mutex
	var seen []recorded
	srv := jsonServer(t, 200, okBody, func(r recorded) { mu.Lock(); seen = append(seen, r); mu.Unlock() })
	a := newTestAdapter(t, srv.URL, pool())

	if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
		t.Fatal(err)
	}
	st, err := a.ChatStream(t.Context(), userReq("hi"))
	if err == nil {
		_ = st.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("server saw %d requests", len(seen))
	}
	chat, stream := seen[0], seen[1]
	if chat.Method != http.MethodPost || chat.URL != "/v1beta/models/gemini-test:generateContent" {
		t.Errorf("chat request = %s %s", chat.Method, chat.URL)
	}
	if stream.Method != http.MethodPost || stream.URL != "/v1beta/models/gemini-test:streamGenerateContent?alt=sse" {
		t.Errorf("stream request = %s %s", stream.Method, stream.URL)
	}
	for name, tc := range map[string]struct {
		r      recorded
		accept string
	}{"chat": {chat, "application/json"}, "stream": {stream, "text/event-stream"}} {
		h := tc.r.Header
		if h.Get("x-goog-api-key") != testSecret {
			t.Errorf("%s: x-goog-api-key = %q", name, h.Get("x-goog-api-key"))
		}
		if h.Get("Authorization") != "" {
			t.Errorf("%s: Authorization header sent: %q", name, h.Get("Authorization"))
		}
		if h.Get("Content-Type") != "application/json" || h.Get("Accept") != tc.accept || h.Get("User-Agent") != "zapway" {
			t.Errorf("%s: headers = %v", name, h)
		}
	}
	var body map[string]any
	if err := json.Unmarshal(chat.Body, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["model"]; ok {
		t.Errorf("body carries a model field: %s", chat.Body)
	}
}

func TestChatDecodesAndReturnsUntypedNil(t *testing.T) {
	srv := jsonServer(t, 200, okBody, nil)
	a := newTestAdapter(t, srv.URL, pool())
	resp, err := a.Chat(t.Context(), userReq("hi"))
	if err != nil || resp == nil {
		t.Fatalf("resp=%v err=%#v", resp, err)
	}
	if resp.ID != "resp_synthetic_1" || resp.Choices[0].Message.Content.Text() != "hi" || resp.Usage.TotalTokens != 5 {
		t.Errorf("resp = %+v", resp)
	}
}

func TestChatFailures(t *testing.T) {
	t.Run("undecodable 200 body is upstream", func(t *testing.T) {
		for name, body := range map[string]string{"html": "<html>", "array": `[1,2]`, "empty object": `{}`} {
			t.Run(name, func(t *testing.T) {
				a := newTestAdapter(t, jsonServer(t, 200, body, nil).URL, pool())
				if _, err := a.Chat(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindUpstream {
					t.Fatalf("err = %v, want KindUpstream", err)
				}
			})
		}
	})
	t.Run("oversized success body is upstream", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"responseId":"`)
			chunk := strings.Repeat("a", 1<<20)
			for range 33 {
				_, _ = io.WriteString(w, chunk)
			}
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, pool())
		if _, err := a.Chat(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindUpstream {
			t.Fatalf("err = %v, want KindUpstream", err)
		}
	})
	t.Run("request errors never reach the network", func(t *testing.T) {
		var hits atomic.Int32
		srv := jsonServer(t, 200, okBody, func(recorded) { hits.Add(1) })
		a := newTestAdapter(t, srv.URL, pool())
		bad := userReq("hi")
		bad.Model = "a/b"
		if _, err := a.Chat(t.Context(), bad); gwerr.KindOf(err) != gwerr.KindBadRequest {
			t.Errorf("Chat err = %v, want KindBadRequest", err)
		}
		if _, err := a.ChatStream(t.Context(), bad); gwerr.KindOf(err) != gwerr.KindBadRequest {
			t.Errorf("ChatStream err = %v, want KindBadRequest", err)
		}
		if hits.Load() != 0 {
			t.Errorf("server saw %d requests", hits.Load())
		}
	})
	t.Run("large error body is bounded", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"message":"`+strings.Repeat("m", 1<<20)+`"}}`)
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, pool())
		_, err := a.Chat(t.Context(), userReq("hi"))
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindBadRequest || len(ge.Message) > gwerr.MaxMessageLen {
			t.Fatalf("err = %#v", err)
		}
	})
}

func TestContextCancel(t *testing.T) {
	t.Run("cancelled before the call", func(t *testing.T) {
		a := newTestAdapter(t, "http://127.0.0.1:9", pool())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var ge *gwerr.Error
		_, err := a.Chat(ctx, userReq("hi"))
		if !errors.Is(err, context.Canceled) || errors.As(err, &ge) {
			t.Fatalf("err = %#v, want a bare context.Canceled", err)
		}
	})
	t.Run("cancelled while the server holds the request", func(t *testing.T) {
		started := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			close(started)
			<-r.Context().Done()
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, pool())
		ctx, cancel := context.WithCancel(t.Context())
		go func() { <-started; cancel() }()
		var ge *gwerr.Error
		_, err := a.Chat(ctx, userReq("hi"))
		if !errors.Is(err, context.Canceled) || errors.As(err, &ge) {
			t.Fatalf("err = %#v, want a bare context.Canceled", err)
		}
	})
}

// TestNoSecretInOutput checks that the credential never shows up in an error
// (in any formatting verb) or in the log output of a failed or successful call.
func TestNoSecretInOutput(t *testing.T) {
	const textFrame = "data: {\"responseId\":\"r\",\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"a\"}]}}]}\n\n"
	const errFrame = "data: {\"error\":{\"code\":503,\"message\":\"down\",\"status\":\"UNAVAILABLE\"}}\n\n"
	const goodErr = `{"error":{"code":401,"message":"API key not valid","status":"UNAUTHENTICATED"}}`

	tests := []struct {
		name   string
		status int
		body   string
		call   string // chat, stream, drain, list
	}{
		{"chat 401", 401, goodErr, "chat"},
		{"chat 500 html", 500, "<html>oops</html>", "chat"},
		{"chat undecodable 200", 200, "not json", "chat"},
		{"chat success", 200, okBody, "chat"},
		{"stream 429", 429, `{"error":{"code":429,"message":"slow","status":"RESOURCE_EXHAUSTED"}}`, "stream"},
		{"stream error frame first", 200, errFrame, "stream"},
		{"stream mid-stream error", 200, textFrame + errFrame, "drain"},
		{"stream truncated", 200, textFrame, "drain"},
		{"list models 403", 403, goodErr, "list"},
		{"list models undecodable", 200, "[", "list"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			var logs syncBuf
			a := newTestAdapterLog(t, srv.URL, "", pool(), &logs)
			err := runCall(t, a, tc.call)
			assertNoSecret(t, err, logs.String())
		})
	}

	t.Run("failed dial", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		base := srv.URL
		srv.Close()
		var logs syncBuf
		a := newTestAdapterLog(t, base, "", pool(), &logs)
		for _, call := range []string{"chat", "stream", "list"} {
			err := runCall(t, a, call)
			if err == nil {
				t.Fatalf("%s: dial to a closed server succeeded", call)
			}
			assertNoSecret(t, err, logs.String())
		}
	})
}

func runCall(t *testing.T, a *Adapter, call string) error {
	t.Helper()
	switch call {
	case "chat":
		_, err := a.Chat(t.Context(), userReq("hi"))
		return err
	case "list":
		_, err := a.ListModels(t.Context())
		return err
	}
	st, err := a.ChatStream(t.Context(), userReq("hi"))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	if call == "stream" {
		return nil
	}
	for {
		if _, err := st.Next(t.Context()); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func assertNoSecret(t *testing.T, err error, logs string) {
	t.Helper()
	if err != nil {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			if out := fmt.Sprintf(verb, err); containsSecret(out) {
				t.Errorf("error formatted with %s leaks the credential: %s", verb, out)
			}
		}
		var ge *gwerr.Error
		if errors.As(err, &ge) {
			if out := fmt.Sprintf("%+v %#v", ge, ge); containsSecret(out) {
				t.Errorf("gwerr.Error formatting leaks the credential: %s", out)
			}
		}
	}
	if containsSecret(logs) {
		t.Errorf("log output leaks the credential: %s", logs)
	}
}

// TestKeyNeverInURL checks that the credential travels only in x-goog-api-key.
func TestKeyNeverInURL(t *testing.T) {
	var mu sync.Mutex
	var seen []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, recorded{Method: r.Method, URL: r.URL.String(), Header: r.Header.Clone()})
		mu.Unlock()
		switch {
		case strings.Contains(r.URL.Path, "/models/"):
			if r.URL.Query().Get("alt") == "sse" {
				_, _ = io.WriteString(w, "data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}\n\n")
				return
			}
			_, _ = io.WriteString(w, okBody)
		default:
			_, _ = io.WriteString(w, `{"models":[]}`)
		}
	}))
	defer srv.Close()
	a := newTestAdapter(t, srv.URL, pool())

	if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
		t.Fatal(err)
	}
	st, err := a.ChatStream(t.Context(), userReq("hi"))
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if _, err := a.ListModels(t.Context()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Fatalf("server saw %d requests, want 3", len(seen))
	}
	for _, r := range seen {
		if r.Header.Get("x-goog-api-key") != testSecret {
			t.Errorf("%s: credential not sent in x-goog-api-key", r.URL)
		}
		if containsSecret(r.URL) {
			t.Errorf("credential appears in the request URL: %s", r.URL)
		}
		u, perr := url.Parse(r.URL)
		if perr != nil {
			t.Fatal(perr)
		}
		if u.Query().Has("key") {
			t.Errorf("request URL has a key= parameter: %s", r.URL)
		}
	}

	t.Run("failed dial error text", func(t *testing.T) {
		dead := httptest.NewServer(http.NotFoundHandler())
		base := dead.URL
		dead.Close()
		b := newTestAdapter(t, base, pool())
		_, err := b.Chat(t.Context(), userReq("hi"))
		if err == nil {
			t.Fatal("dial to a closed server succeeded")
		}
		var ue *url.Error
		if !errors.As(err, &ue) {
			t.Fatalf("err = %v, want a *url.Error in the chain", err)
		}
		if containsSecret(ue.Error()) || containsSecret(ue.URL) || containsSecret(err.Error()) {
			t.Errorf("transport error text leaks the credential: %v", err)
		}
	})
}

func TestListModels(t *testing.T) {
	t.Run("paginates and filters on generateContent", func(t *testing.T) {
		var mu sync.Mutex
		var urls []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			urls = append(urls, r.URL.String())
			mu.Unlock()
			if r.URL.Query().Get("pageToken") == "" {
				_, _ = io.WriteString(w, `{"models":[
					{"name":"models/gemini-a","displayName":"Gemini A","inputTokenLimit":1048576,"outputTokenLimit":8192,"supportedGenerationMethods":["generateContent","countTokens"]},
					{"name":"models/embed-a","displayName":"Embed A","supportedGenerationMethods":["embedContent"]}
				],"nextPageToken":"p 2&x"}`)
				return
			}
			_, _ = io.WriteString(w, `{"models":[
				{"name":"models/gemini-b","supportedGenerationMethods":["streamGenerateContent","generateContent"]},
				{"name":"models/aqa","supportedGenerationMethods":["generateAnswer"]},
				{"name":"models/no-methods"}
			]}`)
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, pool())
		got, err := a.ListModels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		want := []provider.ModelInfo{
			{ID: "gemini-a", DisplayName: "Gemini A", ContextWindow: 1048576, MaxOutputTokens: 8192},
			{ID: "gemini-b", DisplayName: "gemini-b"},
		}
		if len(got) != len(want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
		for i := range want {
			if got[i].ID != want[i].ID || got[i].DisplayName != want[i].DisplayName ||
				got[i].ContextWindow != want[i].ContextWindow || got[i].MaxOutputTokens != want[i].MaxOutputTokens {
				t.Errorf("model %d = %+v, want %+v", i, got[i], want[i])
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if len(urls) != 2 || urls[0] != "/v1beta/models?pageSize=1000" || urls[1] != "/v1beta/models?pageSize=1000&pageToken=p+2%26x" {
			t.Errorf("request urls = %q", urls)
		}
	})
	t.Run("page cap", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := hits.Add(1)
			_, _ = fmt.Fprintf(w, `{"models":[{"name":"models/m%d","supportedGenerationMethods":["generateContent"]}],"nextPageToken":"t%d"}`, n, n)
		}))
		defer srv.Close()
		a := newTestAdapter(t, srv.URL, pool())
		got, err := a.ListModels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if hits.Load() != maxModelPages || len(got) != maxModelPages {
			t.Errorf("pages fetched = %d, models = %d, want %d each", hits.Load(), len(got), maxModelPages)
		}
	})
	t.Run("api_version in the path", func(t *testing.T) {
		var path string
		srv := jsonServer(t, 200, `{}`, func(r recorded) { path = r.URL })
		a := newTestAdapterLog(t, srv.URL, `{"api_version":"v1"}`, pool(), nil)
		if _, err := a.ListModels(t.Context()); err != nil {
			t.Fatal(err)
		}
		if path != "/v1/models?pageSize=1000" {
			t.Errorf("path = %q", path)
		}
	})
	t.Run("empty list", func(t *testing.T) {
		a := newTestAdapter(t, jsonServer(t, 200, `{}`, nil).URL, pool())
		got, err := a.ListModels(t.Context())
		if err != nil || len(got) != 0 {
			t.Fatalf("got %+v err=%v", got, err)
		}
	})
	for _, status := range []int{404, 405} {
		t.Run(fmt.Sprintf("%d is ErrNotSupported", status), func(t *testing.T) {
			a := newTestAdapter(t, jsonServer(t, status, `{"error":{"code":404,"message":"nf","status":"NOT_FOUND"}}`, nil).URL, pool())
			if _, err := a.ListModels(t.Context()); !errors.Is(err, provider.ErrNotSupported) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	t.Run("401 is auth", func(t *testing.T) {
		a := newTestAdapter(t, jsonServer(t, 401, `{"error":{"code":401,"message":"no","status":"UNAUTHENTICATED"}}`, nil).URL, pool())
		if _, err := a.ListModels(t.Context()); gwerr.KindOf(err) != gwerr.KindAuth {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("500 is retryable", func(t *testing.T) {
		a := newTestAdapter(t, jsonServer(t, 500, `{}`, nil).URL, pool())
		if _, err := a.ListModels(t.Context()); gwerr.KindOf(err) != gwerr.KindRetryable {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("undecodable body is upstream", func(t *testing.T) {
		a := newTestAdapter(t, jsonServer(t, 200, `<html>`, nil).URL, pool())
		if _, err := a.ListModels(t.Context()); gwerr.KindOf(err) != gwerr.KindUpstream {
			t.Fatalf("err = %v", err)
		}
	})
}

type report struct {
	ID  string
	Err error
}

type recordingPool struct {
	provider.CredentialPool
	mu      sync.Mutex
	reports []report
}

func (p *recordingPool) Report(id string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reports = append(p.reports, report{id, err})
}

func (p *recordingPool) snapshot() []report {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]report(nil), p.reports...)
}

func TestCredentialReporting(t *testing.T) {
	const textFrame = "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"a\"}]}}]}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("X-Fail") == "1":
			w.WriteHeader(500)
		case strings.HasSuffix(r.URL.Path, "/models"):
			_, _ = io.WriteString(w, `{"models":[]}`)
		case r.URL.Query().Get("alt") == "sse":
			_, _ = io.WriteString(w, textFrame) // no finish reason: the second read fails mid-stream
		default:
			_, _ = io.WriteString(w, okBody)
		}
	}))
	defer srv.Close()

	t.Run("Chat reports once", func(t *testing.T) {
		rp := &recordingPool{CredentialPool: pool()}
		a := newTestAdapter(t, srv.URL, rp)
		if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
			t.Fatal(err)
		}
		if got := rp.snapshot(); len(got) != 1 || got[0].ID != "c1" || got[0].Err != nil {
			t.Fatalf("reports = %+v, want one success for c1", got)
		}
	})
	t.Run("Chat failure reports the error", func(t *testing.T) {
		rp := &recordingPool{CredentialPool: pool()}
		a := newTestAdapter(t, jsonServer(t, 500, `{}`, nil).URL, rp)
		_, err := a.Chat(t.Context(), userReq("hi"))
		got := rp.snapshot()
		if err == nil || len(got) != 1 || got[0].ID != "c1" || gwerr.KindOf(got[0].Err) != gwerr.KindRetryable {
			t.Fatalf("err=%v reports=%+v", err, got)
		}
	})
	t.Run("ChatStream reports at open and not for mid-stream errors", func(t *testing.T) {
		rp := &recordingPool{CredentialPool: pool()}
		a := newTestAdapter(t, srv.URL, rp)
		st, err := a.ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		if got := rp.snapshot(); len(got) != 1 || got[0].Err != nil {
			t.Fatalf("reports after open = %+v, want one success", got)
		}
		_, derr := drain(t, st)
		if gwerr.KindOf(derr) != gwerr.KindRetryable {
			t.Fatalf("mid-stream err = %v, want retryable", derr)
		}
		if got := rp.snapshot(); len(got) != 1 {
			t.Errorf("mid-stream error was reported: %+v", got)
		}
	})
	t.Run("ChatStream open failure reports the error", func(t *testing.T) {
		rp := &recordingPool{CredentialPool: pool()}
		errFrame := "data: {\"error\":{\"code\":429,\"message\":\"q\",\"status\":\"RESOURCE_EXHAUSTED\"}}\n\n"
		a := newTestAdapter(t, jsonServer(t, 200, errFrame, nil).URL, rp)
		if _, err := a.ChatStream(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindQuota {
			t.Fatalf("err = %v", err)
		}
		if got := rp.snapshot(); len(got) != 1 || gwerr.KindOf(got[0].Err) != gwerr.KindQuota {
			t.Fatalf("reports = %+v", got)
		}
	})
	t.Run("one report per attempt", func(t *testing.T) {
		rp := &recordingPool{CredentialPool: pool()}
		a := newTestAdapter(t, srv.URL, rp)
		for range 3 {
			if _, err := a.Chat(t.Context(), userReq("hi")); err != nil {
				t.Fatal(err)
			}
		}
		if n := len(rp.snapshot()); n != 3 {
			t.Errorf("reports = %d, want 3", n)
		}
	})
	t.Run("no credentials is auth", func(t *testing.T) {
		var hits atomic.Int32
		s := jsonServer(t, 200, okBody, func(recorded) { hits.Add(1) })
		a := newTestAdapter(t, s.URL, provider.StaticPool())
		for name, call := range map[string]func() error{
			"chat":   func() error { _, err := a.Chat(t.Context(), userReq("hi")); return err },
			"stream": func() error { _, err := a.ChatStream(t.Context(), userReq("hi")); return err },
			"list":   func() error { _, err := a.ListModels(t.Context()); return err },
		} {
			if err := call(); gwerr.KindOf(err) != gwerr.KindAuth {
				t.Errorf("%s: err = %v, want KindAuth", name, err)
			}
		}
		if hits.Load() != 0 {
			t.Errorf("server saw %d requests without a credential", hits.Load())
		}
	})
	t.Run("Pick error for a done context is not classified", func(t *testing.T) {
		a := newTestAdapter(t, srv.URL, provider.StaticPool())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var ge *gwerr.Error
		_, err := a.Chat(ctx, userReq("hi"))
		if !errors.Is(err, context.Canceled) || errors.As(err, &ge) {
			t.Fatalf("err = %#v, want a bare context.Canceled", err)
		}
	})
}

func TestRedirectNotFollowed(t *testing.T) {
	for _, call := range []string{"chat", "stream", "list"} {
		t.Run(call, func(t *testing.T) {
			var targetHits atomic.Int32
			var leaked atomic.Bool
			target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				if r.Header.Get("x-goog-api-key") != "" {
					leaked.Store(true)
				}
			}))
			defer target.Close()
			redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound) //nolint:gosec // G710: the test server redirects on purpose to a loopback target
			}))
			defer redir.Close()

			a := newTestAdapter(t, redir.URL, pool())
			err := runCall(t, a, call)
			var ge *gwerr.Error
			if !errors.As(err, &ge) || ge.Kind != gwerr.KindUpstream || ge.Status != http.StatusFound {
				t.Fatalf("err = %v, want KindUpstream status 302", err)
			}
			if targetHits.Load() != 0 || leaked.Load() {
				t.Errorf("redirect target received %d requests, key leaked=%v", targetHits.Load(), leaked.Load())
			}
		})
	}
}
