package telemetry

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/zapway/zapway/internal/canonical"
)

// exportLogEvery rate-limits the export failure warning.
const exportLogEvery = 30 * time.Second

// TracingOptions configure OTLP trace export.
type TracingOptions struct {
	ServiceVersion string
	Logger         *slog.Logger // nil discards
	Metrics        *Metrics     // nil: export counters are not kept
	// Exporter replaces the OTLP/HTTP exporter in tests.
	Exporter sdktrace.SpanExporter
}

// Tracing turns usage events into OTLP spans that follow the OpenTelemetry
// GenAI semantic conventions. Spans never carry bodies, headers or request
// tags.
type Tracing struct {
	provider *sdktrace.TracerProvider
	tracer   trace.Tracer
}

// NewTracing builds the OTLP/HTTP exporter and its batch processor. The
// endpoint, headers, TLS, timeout, sampler, batch and resource settings come
// from the standard OTEL_* environment variables. It does not dial: an
// unreachable collector costs dropped spans, never startup or request latency.
func NewTracing(ctx context.Context, o TracingOptions) (*Tracing, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	exp := o.Exporter
	if exp == nil {
		var err error
		if exp, err = otlptracehttp.New(ctx); err != nil {
			return nil, fmt.Errorf("otlp exporter: %w", err)
		}
	}
	res, err := resource.New(ctx,
		resource.WithAttributes(
			attribute.String("service.name", "zapway"),
			attribute.String("service.version", o.ServiceVersion),
		),
		resource.WithTelemetrySDK(),
		resource.WithFromEnv(), // last, so OTEL_SERVICE_NAME wins
	)
	if err != nil {
		return nil, fmt.Errorf("otel resource: %w", err)
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithIDGenerator(idGenerator{}),
		sdktrace.WithBatcher(&countingExporter{next: exp, log: o.Logger, metrics: o.Metrics}),
	)
	return &Tracing{provider: tp, tracer: tp.Tracer("github.com/zapway/zapway")}, nil
}

// Shutdown exports the queued spans and stops the exporter, bounded by ctx.
func (t *Tracing) Shutdown(ctx context.Context) error { return t.provider.Shutdown(ctx) }

// operationName maps an ingress surface to gen_ai.operation.name.
func operationName(s canonical.Surface) string {
	switch s {
	case canonical.SurfaceEmbeddings:
		return "embeddings"
	case canonical.SurfaceSpeech:
		return "text_to_speech"
	case canonical.SurfaceTranscriptions:
		return "speech_to_text"
	case canonical.SurfaceDecisions:
		return "decisions"
	}
	return "chat"
}

// genAIProvider maps an adapter type to the gen_ai.provider.name value the
// conventions define. Other types are reported as they are.
func genAIProvider(providerType string) string {
	switch providerType {
	case "azure-openai":
		return "azure.ai.openai"
	case "azure-foundry":
		return "azure.ai.inference"
	case "bedrock":
		return "aws.bedrock"
	case "gemini":
		return "gcp.gemini"
	case "vertex":
		return "gcp.vertex_ai"
	}
	return providerType
}

// record starts and ends one span for ev. The SDK queues it without blocking
// and drops it when the queue is full.
func (t *Tracing) record(ev Event, providerType string) {
	start := ev.Time
	if start.IsZero() {
		start = time.Now()
	}
	op := operationName(ev.Surface)
	name := op
	if ev.Model != "" {
		name += " " + ev.Model
	}

	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", op),
		attribute.String("zapway.trace_id", ev.TraceID),
		attribute.String("zapway.surface", string(ev.Surface)),
		attribute.String("zapway.outcome", string(ev.Outcome)),
		attribute.Bool("zapway.stream", ev.Stream),
	}
	str := func(k, v string) {
		if v != "" {
			attrs = append(attrs, attribute.String(k, v))
		}
	}
	num := func(k string, v int) {
		if v > 0 {
			attrs = append(attrs, attribute.Int(k, v))
		}
	}
	str("gen_ai.provider.name", genAIProvider(providerType))
	str("gen_ai.request.model", ev.Model)
	str("zapway.provider.slug", ev.ProviderSlug)
	str("zapway.org_id", ev.OrgID)
	str("zapway.team_id", ev.TeamID)
	str("zapway.key_id", ev.KeyID)
	str("zapway.user_id", ev.UserID)
	num("http.response.status_code", ev.Status)
	num("zapway.attempts", ev.Attempts)
	num("zapway.fallbacks", ev.Fallbacks)
	if ev.UsageSource != UsageNone {
		attrs = append(attrs,
			attribute.Int("gen_ai.usage.input_tokens", ev.Usage.PromptTokens),
			attribute.Int("gen_ai.usage.output_tokens", ev.Usage.CompletionTokens),
			attribute.String("zapway.usage.source", string(ev.UsageSource)),
		)
		num("gen_ai.usage.cache_read.input_tokens", ev.Usage.CachedTokens)
		num("gen_ai.usage.cache_creation.input_tokens", ev.Usage.CacheCreationTokens)
	}
	if ev.Priced {
		attrs = append(attrs, attribute.Float64("zapway.cost_usd", float64(ev.CostNanoUSD)/1e9))
	}
	if ev.TTFB > 0 {
		attrs = append(attrs, attribute.Int64("zapway.ttfb_ms", ev.TTFB.Milliseconds()))
	}
	failed := ev.Outcome == OutcomeError || ev.Outcome == OutcomeStreamError
	errType := ev.ErrorKind
	if failed && errType == "" {
		errType = strconv.Itoa(ev.Status)
	}
	str("error.type", errType)

	ctx := context.WithValue(context.Background(), traceIDKey{}, ev.TraceID)
	_, span := t.tracer.Start(ctx, name,
		trace.WithNewRoot(),
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithTimestamp(start),
		trace.WithAttributes(attrs...),
	)
	if failed {
		span.SetStatus(codes.Error, errType)
	}
	span.End(trace.WithTimestamp(start.Add(ev.Latency)))
}

type traceIDKey struct{}

// idGenerator makes the gateway's trace id (x-gw-trace-id) the OTEL trace id,
// so a response header leads straight to its span.
type idGenerator struct{}

// NewIDs implements sdktrace.IDGenerator.
func (g idGenerator) NewIDs(ctx context.Context) (trace.TraceID, trace.SpanID) {
	var tid trace.TraceID
	s, _ := ctx.Value(traceIDKey{}).(string)
	if b, err := hex.DecodeString(s); err == nil && len(b) == len(tid) {
		copy(tid[:], b)
	}
	if !tid.IsValid() {
		_, _ = rand.Read(tid[:]) // crypto/rand.Read never returns an error on supported platforms
	}
	return tid, g.NewSpanID(ctx, tid)
}

// NewSpanID implements sdktrace.IDGenerator.
func (idGenerator) NewSpanID(context.Context, trace.TraceID) trace.SpanID {
	var sid trace.SpanID
	_, _ = rand.Read(sid[:])
	return sid
}

// countingExporter counts exports and reports failures through slog. It
// swallows the error so the SDK does not also print it with the global logger.
type countingExporter struct {
	next    sdktrace.SpanExporter
	log     *slog.Logger
	metrics *Metrics
	lastLog atomic.Int64
}

// ExportSpans implements sdktrace.SpanExporter.
func (e *countingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	err := e.next.ExportSpans(ctx, spans)
	if err == nil {
		if e.metrics != nil {
			e.metrics.exportedSpans.Add(float64(len(spans)))
		}
		return nil
	}
	if e.metrics != nil {
		e.metrics.exportFailures.Inc()
	}
	now, last := time.Now().UnixNano(), e.lastLog.Load()
	if now-last >= int64(exportLogEvery) && e.lastLog.CompareAndSwap(last, now) {
		e.log.Warn("otlp trace export failed; spans dropped", "spans", len(spans), "error", err.Error())
	}
	return nil
}

// Shutdown implements sdktrace.SpanExporter.
func (e *countingExporter) Shutdown(ctx context.Context) error { return e.next.Shutdown(ctx) }
