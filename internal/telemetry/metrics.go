package telemetry

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/zapway/zapway/internal/secrets"
)

// Caps on label values that come from the config or from error classification.
// Past a cap, new values are reported as otherLabel.
const (
	maxModelSeries = 500
	maxErrorKinds  = 64
	otherLabel     = "other"
)

// Metrics holds the gateway's Prometheus collectors on a private registry. No
// label carries a key, user, team, org, trace id or request tag.
type Metrics struct {
	reg *prometheus.Registry

	requests, errors, tokens, cost, attempts, fallbacks *prometheus.CounterVec
	duration, ttfb                                      *prometheus.HistogramVec
	exportedSpans, exportFailures                       prometheus.Counter

	mu     sync.Mutex
	models map[[2]string]struct{}
	kinds  map[string]struct{}
}

// NewMetrics returns a Metrics with the Go runtime and process collectors.
func NewMetrics() *Metrics {
	buckets := []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60, 120, 300}
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	}
	histogram := func(name, help string, labels ...string) *prometheus.HistogramVec {
		return prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: name, Help: help, Buckets: buckets}, labels)
	}
	m := &Metrics{
		reg:       prometheus.NewRegistry(),
		requests:  counter("zapway_requests_total", "Finished requests.", "surface", "provider", "model", "outcome", "status"),
		errors:    counter("zapway_request_errors_total", "Failed requests by error kind.", "surface", "provider", "error_kind"),
		tokens:    counter("zapway_tokens_total", "Tokens. cache_read and cache_creation are subsets of input.", "provider", "model", "type"),
		cost:      counter("zapway_cost_usd_total", "Cost of priced requests in US dollars.", "provider", "model"),
		attempts:  counter("zapway_upstream_attempts_total", "Upstream tries, retries included, by the provider that served or was tried last.", "provider"),
		fallbacks: counter("zapway_fallbacks_total", "Fallbacks to another target, by the provider that served or was tried last.", "provider"),
		duration:  histogram("zapway_request_duration_seconds", "Request duration.", "surface", "provider", "model", "stream"),
		ttfb:      histogram("zapway_time_to_first_byte_seconds", "Time to first byte of streamed responses.", "provider", "model"),
		exportedSpans: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "zapway_otlp_exported_spans_total", Help: "Spans accepted by the OTLP endpoint."}),
		exportFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "zapway_otlp_export_failures_total", Help: "Failed OTLP export batches."}),
		models: map[[2]string]struct{}{},
		kinds:  map[string]struct{}{},
	}
	m.reg.MustRegister(m.requests, m.errors, m.tokens, m.cost, m.attempts, m.fallbacks, m.duration, m.ttfb,
		m.exportedSpans, m.exportFailures,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// WatchWrongKeys exports the count of requests refused for a wrong key. Call it
// at most once.
func (m *Metrics) WatchWrongKeys(total func() int64) {
	m.reg.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{
		Name: "zapway_auth_failures_total", Help: "Data-plane requests with a key that was not accepted."},
		func() float64 { return float64(total()) }))
}

// WatchPipeline exports the usage pipeline's loss counters. Call it at most
// once.
func (m *Metrics) WatchPipeline(stats func() Stats) {
	add := func(name, help string, get func(Stats) int64) {
		m.reg.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: name, Help: help},
			func() float64 { return float64(get(stats())) }))
	}
	add("zapway_usage_overflow_events_total", "Usage events folded directly because the queue was full.",
		func(s Stats) int64 { return s.OverflowFolded })
	add("zapway_usage_bodies_dropped_total", "Traced bodies shed under load.",
		func(s Stats) int64 { return s.BodiesDropped })
	add("zapway_usage_flush_errors_total", "Failed usage rollup writes.",
		func(s Stats) int64 { return s.FlushErrors })
	add("zapway_usage_lost_rows_total", "Usage rows abandoned at shutdown.",
		func(s Stats) int64 { return s.LostRows })
}

// Handler serves the metrics in the Prometheus text format. With a non-zero
// token the request needs "Authorization: Bearer <token>".
func (m *Metrics) Handler(token secrets.Secret) http.Handler {
	h := promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
	if token.IsZero() {
		return h
	}
	want := sha256.Sum256([]byte(token.Reveal()))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		sum := sha256.Sum256([]byte(got))
		if !ok || subtle.ConstantTimeCompare(sum[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// labels returns bounded provider and model label values.
func (m *Metrics) labels(provider, model string, known bool) (string, string) {
	switch {
	case provider == "":
		return "", ""
	case !known:
		return otherLabel, otherLabel
	}
	key := [2]string{provider, model}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.models[key]; !ok {
		if len(m.models) >= maxModelSeries {
			return provider, otherLabel
		}
		m.models[key] = struct{}{}
	}
	return provider, model
}

func (m *Metrics) errorKindLabel(kind string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.kinds[kind]; !ok {
		if len(m.kinds) >= maxErrorKinds {
			return otherLabel
		}
		m.kinds[kind] = struct{}{}
	}
	return kind
}

// observe records one event. known says whether ev.ProviderSlug is a
// configured provider.
func (m *Metrics) observe(ev Event, known bool) {
	// Label values must be valid UTF-8 or WithLabelValues panics.
	valid := func(s string) string { return strings.ToValidUTF8(s, "?") }
	provider, model := m.labels(valid(ev.ProviderSlug), valid(ev.Model), known)
	surface := string(ev.Surface)
	status := otherLabel
	if ev.Status >= 0 && ev.Status < 600 {
		status = strconv.Itoa(ev.Status)
	}
	m.requests.WithLabelValues(surface, provider, model, string(ev.Outcome), status).Inc()
	if ev.ErrorKind != "" {
		m.errors.WithLabelValues(surface, provider, m.errorKindLabel(valid(ev.ErrorKind))).Inc()
	}
	m.duration.WithLabelValues(surface, provider, model, strconv.FormatBool(ev.Stream)).Observe(ev.Latency.Seconds())
	if ev.TTFB > 0 {
		m.ttfb.WithLabelValues(provider, model).Observe(ev.TTFB.Seconds())
	}
	if ev.UsageSource != UsageNone {
		for _, t := range []struct {
			name string
			n    int
		}{
			{"input", ev.Usage.PromptTokens},
			{"output", ev.Usage.CompletionTokens},
			{"cache_read", ev.Usage.CachedTokens},
			{"cache_creation", ev.Usage.CacheCreationTokens},
		} {
			if t.n > 0 {
				m.tokens.WithLabelValues(provider, model, t.name).Add(float64(t.n))
			}
		}
	}
	if ev.Priced && ev.CostNanoUSD > 0 {
		m.cost.WithLabelValues(provider, model).Add(float64(ev.CostNanoUSD) / 1e9)
	}
	if ev.Attempts > 0 {
		m.attempts.WithLabelValues(provider).Add(float64(ev.Attempts))
	}
	if ev.Fallbacks > 0 {
		m.fallbacks.WithLabelValues(provider).Add(float64(ev.Fallbacks))
	}
}
