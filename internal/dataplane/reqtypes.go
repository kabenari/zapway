package dataplane

// Request types (WI-87): picking the requests to label in the background, and
// the in-process decision call the labelling uses. Nothing here changes or
// delays a request: picking is a few comparisons and one random number, and the
// offer at the end never blocks.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// SourceRequestTypes is the TagSource value of a label call. No guardrail
// applies to it, its bodies are never request logged, and it is never labelled.
const SourceRequestTypes = "request_types"

// LabelSample is one finished request offered for labelling. Body is the request
// after input guardrails: the receiver keeps it in memory only and must not
// change it.
type LabelSample struct {
	Time                                   time.Time
	OrgID, KeyID, TeamID, ServiceAccountID string
	Provider, Model                        string // what served it
	Surface                                canonical.Surface
	InputTokens, OutputTokens, CostNanoUSD int64
	Body                                   []byte
}

// Labeller takes the requests to label. Offer must return at once: it reports
// false when the sample is dropped.
type Labeller interface{ Offer(LabelSample) bool }

// pickForLabel remembers body when this request is one to label.
func (c *call) pickForLabel(snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, body []byte) {
	// Only the data-plane listener's own requests: never a job, a label call, a
	// judge, a skill, a benchmark or the playground.
	if c.h.labeller == nil || c.job != nil || c.source != "" {
		return
	}
	rt := snap.RequestTypes(key.OrgID)
	if rt == nil || !rt.Covers(key) || eff.ZeroRetention() || eff.TargetDenied(rt.Model) ||
		(rt.Backup != "" && eff.TargetDenied(rt.Backup)) {
		return
	}
	if rt.Share < 100 && c.h.rand(100) >= rt.Share {
		return
	}
	c.labelBody, c.serviceAccountID = body, key.ServiceAccountID
}

// offerLabel hands a successful picked request on.
func (c *call) offerLabel() {
	if c.labelBody == nil || c.ev.Outcome != telemetry.OutcomeOK {
		return
	}
	c.h.labeller.Offer(LabelSample{Time: c.ev.Time, OrgID: c.ev.OrgID, KeyID: c.ev.KeyID, TeamID: c.ev.TeamID,
		ServiceAccountID: c.serviceAccountID, Provider: c.ev.ProviderSlug, Model: c.ev.Model, Surface: c.ev.Surface,
		InputTokens: int64(c.ev.Usage.PromptTokens), OutputTokens: int64(c.ev.Usage.CompletionTokens),
		CostNanoUSD: c.ev.CostNanoUSD, Body: c.labelBody})
}

// DecideAsKey sends one /v1/decisions body as the key keyID through the whole
// pipeline: its budget, limits and model access apply and it is recorded as
// usage tagged SourceRequestTypes. It returns the reply the endpoint would give
// and the finished usage event. unbilled is true when no provider can have
// billed the call: none was sent, or every try was refused. Async jobs cannot
// reach it.
func (g *Gateway) DecideAsKey(ctx context.Context, keyID string, body []byte) (status int, reply []byte, ev telemetry.Event, unbilled bool, err error) {
	c, rec, err := g.chat.decision(ctx, &jobCall{keyID: keyID, source: SourceRequestTypes, judge: true}, newTraceID(), body, nil)
	if err != nil {
		return 0, nil, telemetry.Event{}, true, err
	}
	return rec.status, rec.body.Bytes(), c.ev, !c.maybeBilled, nil
}

// decision runs one in-process /v1/decisions call as j's key. tags are the
// metadata of the request it is asked about, if any.
func (h *chatHandler) decision(ctx context.Context, j *jobCall, trace string, body []byte, tags map[string]string) (*call, *judgeReply, error) {
	hr, err := http.NewRequestWithContext(context.WithValue(ctx, ctxTraceID, trace), http.MethodPost, "/v1/decisions", bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	hr.Header = http.Header{}
	if len(tags) > 0 {
		raw, err := json.Marshal(tags)
		if err != nil {
			return nil, nil, err
		}
		hr.Header.Set(headerMetadata, string(raw))
	}
	rec := &judgeReply{header: http.Header{}}
	c := h.newCall(rec, hr, canonical.SurfaceDecisions)
	// judge: no guardrail applies, as for an AI judge's question.
	c.job, c.source = j, j.source
	c.ev.TraceID, c.ri = trace, &reqInfo{}
	func() {
		defer c.finish()
		c.runDecision()
	}()
	return c, rec, nil
}

// refusedUnbilled reports whether a failed try cannot have been billed: the
// provider answered with an error status, or the request was never sent. A
// timeout or a lost connection may have been.
func refusedUnbilled(err error) bool {
	if errors.Is(err, provider.ErrNoCredentials) {
		return true
	}
	var ge *gwerr.Error
	return errors.As(err, &ge) && (ge.Status >= http.StatusBadRequest || ge.Kind == gwerr.KindBadRequest)
}

// LabelPrice returns what model costs a label call paid by the key. The key
// must be usable with complete limits, keep data and have no routing config or
// required metadata; the model must be a concrete, allowed, priced one. The
// error is a *BenchmarkRefusal.
func (g *Gateway) LabelPrice(keyID, model string) (pricing.Rates, error) {
	rates, err := g.BenchmarkPrice(keyID, "", model)
	var refusal *BenchmarkRefusal
	if errors.As(err, &refusal) {
		words := strings.NewReplacer("run a benchmark", "pay for labels", "benchmarks cannot be stored", "it cannot pay for labels",
			"benchmarks do not send", "label calls do not send", "aliases cannot be benchmarked", "aliases cannot be used")
		return pricing.Rates{}, benchRefuse(refusal.Code, words.Replace(refusal.Message))
	}
	return rates, err
}
