package dataplane

// What benchmarks (internal/benchmark, WI-77) ask of the data plane before they
// send anything. The calls themselves go through RunAsKey, so limits, budget,
// allow list and guardrails are those of a real request. Everything here reads
// the snapshot only.

import (
	"context"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/telemetry"
)

// SourceBenchmark is the TagSource value of a benchmark's calls. Their bodies
// are never request logged.
const SourceBenchmark = "benchmark"

// BenchmarkRefusal says why a key or a model cannot be benchmarked.
type BenchmarkRefusal struct{ Code, Message string }

func (e *BenchmarkRefusal) Error() string { return e.Message }

func benchRefuse(code, message string) error { return &BenchmarkRefusal{Code: code, Message: message} }

// benchmarkKey resolves a key that may pay for a benchmark of teamID's rows.
func (g *Gateway) benchmarkKey(keyID, teamID string) (orgID string, eff *policy.Effective, err error) {
	h := g.chat
	snap := h.snaps.Current()
	key, ok := liveKey(snap, keyID, h.now())
	if !ok {
		return "", nil, benchRefuse("key_inactive", "the key is disabled, expired or unknown")
	}
	eff, err = h.policy.Resolve(snap, key)
	switch {
	case err != nil:
		return "", nil, benchRefuse("policy_invalid", "the access policy of this key is invalid")
	case !eff.Complete():
		return "", nil, benchRefuse(errKeyLimitsMissing.Code, "the key has no complete limits")
	case eff.ZeroRetention():
		return "", nil, benchRefuse("zero_retention", "this key keeps no data, so it cannot run a benchmark")
	case key.ConfigID != "":
		return "", nil, benchRefuse("key_has_config", "this key has a routing config, which would choose the model; use a key without one")
	case len(eff.RequiredMetadata()) > 0:
		return "", nil, benchRefuse("metadata_required", "this key requires request metadata, which benchmarks do not send")
	}
	if p, ok := snap.Policy("team", teamID); ok {
		body, err := policy.Parse(p.Body)
		if err != nil || (body.ZeroRetention != nil && *body.ZeroRetention) {
			return "", nil, benchRefuse("zero_retention", "the dataset's team keeps no data, so its benchmarks cannot be stored")
		}
	}
	return key.OrgID, eff, nil
}

// LabelForBenchmark makes one /v1/decisions call as the key for a benchmark of
// a smart config (WI-88). It takes the key's budget and none of its rate limits.
func (g *Gateway) LabelForBenchmark(ctx context.Context, keyID, traceID string, body []byte, timeout time.Duration) (int, []byte, telemetry.Event, error) {
	c, rec, err := g.chat.decision(ctx, &jobCall{keyID: keyID, source: SourceBenchmark, judge: true, forRoute: true,
		timeout: timeout}, traceID, body, nil)
	if err != nil {
		return 0, nil, telemetry.Event{}, err
	}
	return rec.status, rec.body.Bytes(), c.ev, nil
}

// BenchmarkKey reports whether the key may pay for a benchmark of teamID's
// rows. The error is a *BenchmarkRefusal.
func (g *Gateway) BenchmarkKey(keyID, teamID string) error {
	_, _, err := g.benchmarkKey(keyID, teamID)
	return err
}

// BenchmarkPrice returns what model costs the key. model must be a concrete
// provider/model slug that the key allows and that has a price. The error is a
// *BenchmarkRefusal.
func (g *Gateway) BenchmarkPrice(keyID, teamID, model string) (pricing.Rates, error) {
	orgID, eff, err := g.benchmarkKey(keyID, teamID)
	if err != nil {
		return pricing.Rates{}, err
	}
	// The name comes from an admin API caller: clip what is repeated back.
	name := clip(model, 100)
	snap := g.chat.snaps.Current()
	if _, alias := snap.Alias(orgID, model); alias || !strings.Contains(model, "/") {
		return pricing.Rates{}, benchRefuse("unknown_model", "'"+name+"' is not a provider/model name; aliases cannot be benchmarked")
	}
	m, p, ok := snap.Model(orgID, model)
	if !ok {
		return pricing.Rates{}, benchRefuse("unknown_model", "the model '"+name+"' is not set up")
	}
	if eff.CheckRequested(model) != nil || eff.TargetDenied(model) {
		return pricing.Rates{}, benchRefuse("model_not_allowed", "the key does not allow the model '"+name+"'")
	}
	rates, _ := g.chat.pricing.Resolve(p.Type, m.UpstreamID, m.Pricing)
	if !rates.Priced() {
		return pricing.Rates{}, benchRefuse("model_unpriced", "the model '"+name+"' has no price, so its cost cannot be capped")
	}
	return rates, nil
}
