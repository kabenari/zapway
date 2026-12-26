package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

func TestParseOTEL(t *testing.T) {
	const ep = "OTEL_EXPORTER_OTLP_ENDPOINT"
	tests := []struct {
		name    string
		env     map[string]string
		enabled bool
		wantErr string
	}{
		{name: "unset", env: nil},
		{name: "endpoint", env: map[string]string{ep: "http://localhost:4318"}, enabled: true},
		{name: "traces endpoint", env: map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "https://c/v1/traces"}, enabled: true},
		{name: "disabled", env: map[string]string{ep: "http://c", "OTEL_SDK_DISABLED": "TRUE"}},
		{name: "exporter none", env: map[string]string{ep: "http://c", "OTEL_TRACES_EXPORTER": "none"}},
		{name: "no scheme", env: map[string]string{ep: "localhost:4318"}, wantErr: ep},
		{name: "user info", env: map[string]string{ep: "http://u:sekret@c"}, wantErr: ep}, //nolint:gosec // a fake credential the parser must refuse
		{name: "grpc", env: map[string]string{ep: "http://c", "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"}, wantErr: "http/protobuf"},
		{name: "headers", env: map[string]string{ep: "http://c", "OTEL_EXPORTER_OTLP_HEADERS": "authorization=Bearer%20x,x-a=b"}, enabled: true},
		{name: "bad headers", env: map[string]string{ep: "http://c", "OTEL_EXPORTER_OTLP_HEADERS": "sekret"}, wantErr: "HEADERS"},
		{name: "bad escape", env: map[string]string{ep: "http://c", "OTEL_EXPORTER_OTLP_HEADERS": "a=sekret%zz"}, wantErr: "HEADERS"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseOTEL(envFrom(tt.env))
			if tt.wantErr == "" {
				if err != nil || got != tt.enabled {
					t.Fatalf("parseOTEL = %v, %v; want %v", got, err, tt.enabled)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) || strings.Contains(err.Error(), "sekret") {
				t.Fatalf("err = %v, want one naming %q and no value", err, tt.wantErr)
			}
		})
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// otlpReceiver is an OTLP/HTTP trace collector that keeps what it decodes.
type otlpReceiver struct {
	mu       sync.Mutex
	spans    []*tracepb.Span
	resource map[string]string
	auth     string
	raw      bytes.Buffer
}

func (o *otlpReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body = zr
	}
	b, _ := io.ReadAll(body)
	var req collectorpb.ExportTraceServiceRequest
	if r.URL.Path != "/v1/traces" || proto.Unmarshal(b, &req) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.auth = r.Header.Get("Authorization")
	o.raw.Write(b)
	for _, rs := range req.ResourceSpans {
		for _, a := range rs.Resource.GetAttributes() {
			o.resource[a.Key] = a.Value.GetStringValue()
		}
		for _, ss := range rs.ScopeSpans {
			o.spans = append(o.spans, ss.Spans...)
		}
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
}

// TestObservability is the "traces land in a collector" proof: the real run()
// with the standard OTEL variables, a chat request through it, and an OTLP/HTTP
// receiver that decodes the span. It also scrapes /metrics on both planes.
func TestObservability(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(fakeOpenAI))
	t.Cleanup(up.Close)
	col := &otlpReceiver{resource: map[string]string{}}
	colSrv := httptest.NewServer(col)
	t.Cleanup(colSrv.Close)

	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "gw.db")
	st, err := sqlite.Open(ctx, sqlite.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	org, err := st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	prov, err := st.CreateProvider(ctx, store.Provider{OrgID: org.ID, Slug: "ollama", Type: "openai-compatible", Name: "Ollama", BaseURL: up.URL + "/v1", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateModel(ctx, store.Model{ProviderID: prov.ID, Name: "llama3.2", UpstreamID: "llama3.2", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	gk, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	vk, err := st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: org.ID, Name: "k", KeyHash: gk.Hash, KeyPrefix: gk.Prefix})
	if err != nil {
		t.Fatal(err)
	}
	allowUnlimited(t, st, vk.ID)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// The exporter reads the process environment, so these are set for real.
	env := map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": colSrv.URL,
		"OTEL_EXPORTER_OTLP_HEADERS":  "authorization=Bearer%20collector-token",
		"GW_METRICS_TOKEN":            "scrape-token",
		"GW_ALLOWED_PRIVATE_HOSTS":    "127.0.0.1", // the fake upstream
	}
	for k, v := range env {
		t.Setenv(k, v)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	logs := &lockedBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- run(runCtx, []string{"-data-addr", "127.0.0.1:0", "-admin-addr", "127.0.0.1:0", "-db-path", dbPath}, envFrom(env), io.Discard, logs)
	}()

	var dataAddr, adminAddr string
	for deadline := time.Now().Add(20 * time.Second); dataAddr == ""; time.Sleep(10 * time.Millisecond) {
		for _, line := range strings.Split(logs.String(), "\n") {
			var l struct {
				Msg   string `json:"msg"`
				Data  string `json:"data_addr"`
				Admin string `json:"admin_addr"`
			}
			if json.Unmarshal([]byte(line), &l) == nil && l.Msg == "gateway started" {
				dataAddr, adminAddr = l.Data, l.Admin
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("gateway did not start: %s", logs.String())
		}
	}

	code, hdr, body := postChatHeader(t, dataAddr, gk.Plaintext.Reveal(), `{"model":"ollama/llama3.2","messages":[{"role":"user","content":"SENTINEL-PROMPT"}]}`)
	if code != http.StatusOK {
		t.Fatalf("chat = %d %s", code, body)
	}

	get := func(url, token string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := get("http://"+dataAddr+"/metrics", "scrape-token"); code != http.StatusNotFound {
		t.Errorf("data plane /metrics = %d, want 404", code)
	}
	if code, _ := get("http://"+adminAddr+"/metrics", ""); code != http.StatusUnauthorized {
		t.Errorf("/metrics without token = %d, want 401", code)
	}
	code, scrape := get("http://"+adminAddr+"/metrics", "scrape-token")
	want := `zapway_requests_total{model="llama3.2",outcome="ok",provider="ollama",status="200",surface="chat_completions"} 1`
	if code != http.StatusOK || !strings.Contains(scrape, want) {
		t.Errorf("/metrics = %d, missing %s in:\n%s", code, want, scrape)
	}

	cancel() // shutdown flushes the span batch
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, logs.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("gateway did not stop")
	}

	col.mu.Lock()
	defer col.mu.Unlock()
	if len(col.spans) != 1 {
		t.Fatalf("collector got %d spans, want 1: %s", len(col.spans), logs.String())
	}
	span := col.spans[0]
	attrs := map[string]any{}
	for _, a := range span.Attributes {
		switch {
		case a.Value.GetStringValue() != "":
			attrs[a.Key] = a.Value.GetStringValue()
		default:
			attrs[a.Key] = a.Value.GetIntValue()
		}
	}
	for k, v := range map[string]any{
		"gen_ai.operation.name":      "chat",
		"gen_ai.provider.name":       "openai-compatible",
		"gen_ai.request.model":       "llama3.2",
		"gen_ai.usage.input_tokens":  int64(3),
		"gen_ai.usage.output_tokens": int64(1),
	} {
		if attrs[k] != v {
			t.Errorf("attribute %s = %v, want %v", k, attrs[k], v)
		}
	}
	if span.Name != "chat llama3.2" || span.Kind != tracepb.Span_SPAN_KIND_CLIENT {
		t.Errorf("span = %q %v", span.Name, span.Kind)
	}
	if got := hex.EncodeToString(span.TraceId); got != hdr.Get("x-gw-trace-id") {
		t.Errorf("trace id = %s, want x-gw-trace-id %s", got, hdr.Get("x-gw-trace-id"))
	}
	if col.resource["service.name"] != "zapway" {
		t.Errorf("service.name = %q", col.resource["service.name"])
	}
	if col.auth != "Bearer collector-token" {
		t.Errorf("collector Authorization header = %q", col.auth)
	}
	for _, secret := range []string{"SENTINEL-PROMPT", gk.Plaintext.Reveal(), "collector-token", "scrape-token"} {
		if bytes.Contains(col.raw.Bytes(), []byte(secret)) || strings.Contains(scrape, secret) || strings.Contains(logs.String(), secret) {
			t.Errorf("%q leaked into spans, metrics or logs", secret)
		}
	}
	t.Logf("collector received span %q trace_id=%x attributes=%v", span.Name, span.TraceId, attrs)
}
