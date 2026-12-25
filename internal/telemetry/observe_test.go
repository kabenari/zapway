package telemetry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
)

type countSink struct{ n int }

func (c *countSink) Emit(Event) { c.n++ }

func scrape(t *testing.T, m *Metrics) string {
	t.Helper()
	w := httptest.NewRecorder()
	m.Handler(secrets.Secret{}).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	return w.Body.String()
}

func TestObserverMetrics(t *testing.T) {
	m := NewMetrics()
	next := &countSink{}
	o := Observer{Next: next, Metrics: m, ProviderType: func(_, slug string) (string, bool) {
		return "openai", slug == "openai"
	}}
	o.Emit(Event{
		Surface: canonical.SurfaceChatCompletions, ProviderSlug: "openai", Model: "gpt", Status: 200, Outcome: OutcomeOK,
		OrgID: "org-secret", KeyID: "key-secret", UserID: "user-secret", Tags: map[string]string{"t": "tag-secret"},
		Usage: canonical.Usage{PromptTokens: 7, CompletionTokens: 2, CachedTokens: 3}, UsageSource: UsageProvider,
		Priced: true, CostNanoUSD: 2_000_000_000, Latency: time.Second, TTFB: time.Millisecond, Stream: true,
		Attempts: 3, Fallbacks: 1,
	})
	o.Emit(Event{ProviderSlug: "made-up", Model: "also-made-up", Status: 404, Outcome: OutcomeError, ErrorKind: "model_not_found"})
	got := scrape(t, m)
	for _, want := range []string{
		`zapway_requests_total{model="gpt",outcome="ok",provider="openai",status="200",surface="chat_completions"} 1`,
		`zapway_requests_total{model="other",outcome="error",provider="other",status="404",surface=""} 1`,
		`zapway_request_errors_total{error_kind="model_not_found",provider="other",surface=""} 1`,
		`zapway_tokens_total{model="gpt",provider="openai",type="input"} 7`,
		`zapway_tokens_total{model="gpt",provider="openai",type="cache_read"} 3`,
		`zapway_cost_usd_total{model="gpt",provider="openai"} 2`,
		`zapway_upstream_attempts_total{provider="openai"} 3`,
		`zapway_fallbacks_total{provider="openai"} 1`,
		`zapway_time_to_first_byte_seconds_count{model="gpt",provider="openai"} 1`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, leak := range []string{"secret", "made-up"} {
		if strings.Contains(got, leak) {
			t.Errorf("metrics contain %q", leak)
		}
	}
	if next.n != 2 {
		t.Errorf("forwarded %d events, want 2", next.n)
	}
}

func TestMetricsCardinalityIsCapped(t *testing.T) {
	m := NewMetrics()
	for i := range maxModelSeries + 10 {
		m.observe(Event{ProviderSlug: "p", Model: "m" + strconv.Itoa(i), ErrorKind: "k" + strconv.Itoa(i)}, true)
	}
	if len(m.models) != maxModelSeries || len(m.kinds) != maxErrorKinds {
		t.Fatalf("models = %d, kinds = %d", len(m.models), len(m.kinds))
	}
	if got := scrape(t, m); !strings.Contains(got, `zapway_requests_total{model="other",outcome="",provider="p",status="0",surface=""} 10`) {
		t.Error("overflow models were not reported as other")
	}
	m.observe(Event{ProviderSlug: "p", Model: "bad\xff"}, true) // must not panic
}

func TestMetricsToken(t *testing.T) {
	h := NewMetrics().Handler(secrets.NewSecret("tok"))
	for auth, want := range map[string]int{"": 401, "tok": 401, "Bearer nope": 401, "Bearer tok": 200} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil)
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Authorization %q = %d, want %d", auth, w.Code, want)
		}
	}
}

func TestTracingSpans(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr, err := NewTracing(t.Context(), TracingOptions{Exporter: exp})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Unix(1000, 0).UTC()
	Observer{Tracing: tr, ProviderType: func(string, string) (string, bool) { return "bedrock", true }}.Emit(Event{
		TraceID: "0102030405060708090a0b0c0d0e0f10", Time: start, Latency: 2 * time.Second,
		Surface: canonical.SurfaceEmbeddings, ProviderSlug: "aws", Model: "titan", Status: 429, Outcome: OutcomeError,
		ErrorKind: "quota", UsageSource: UsageNone, Tags: map[string]string{"t": "tag-secret"},
	})
	if err := tr.provider.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	s := spans[0]
	if s.Name != "embeddings titan" || s.SpanContext.TraceID().String() != "0102030405060708090a0b0c0d0e0f10" {
		t.Errorf("span = %q %s", s.Name, s.SpanContext.TraceID())
	}
	if s.Parent.IsValid() || !s.StartTime.Equal(start) || s.EndTime.Sub(s.StartTime) != 2*time.Second {
		t.Errorf("parent %v, start %v, end %v", s.Parent, s.StartTime, s.EndTime)
	}
	if s.Status.Code != codes.Error {
		t.Errorf("status = %v", s.Status)
	}
	attrs := map[string]string{}
	for _, a := range s.Attributes {
		attrs[string(a.Key)] = a.Value.String()
		if strings.Contains(a.Value.String(), "tag-secret") {
			t.Errorf("tag in attribute %s", a.Key)
		}
	}
	if attrs["gen_ai.provider.name"] != "aws.bedrock" || attrs["error.type"] != "quota" || attrs["gen_ai.operation.name"] != "embeddings" {
		t.Errorf("attributes = %v", attrs)
	}
	if _, ok := attrs["gen_ai.usage.input_tokens"]; ok {
		t.Error("usage attributes on a request with no usage")
	}
	if err := tr.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type failingExporter struct{}

func (failingExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error {
	return errors.New("collector down")
}
func (failingExporter) Shutdown(context.Context) error { return nil }

func TestTracingExportFailureIsCounted(t *testing.T) {
	m := NewMetrics()
	tr, err := NewTracing(t.Context(), TracingOptions{Exporter: failingExporter{}, Metrics: m})
	if err != nil {
		t.Fatal(err)
	}
	tr.record(Event{}, "")
	if err := tr.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := scrape(t, m); !strings.Contains(got, "zapway_otlp_export_failures_total 1") {
		t.Errorf("failure not counted:\n%s", got)
	}
}
