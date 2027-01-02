// Package telemetry defines the usage-event contract the data plane emits and
// the pipeline behind it: a bounded queue, one batch writer and per-minute
// usage rollups.
package telemetry

import (
	"time"

	"github.com/zapway/zapway/internal/canonical"
)

// Outcome is how a request ended.
type Outcome string

// Outcome values.
const (
	// OutcomeOK means the response was delivered in full.
	OutcomeOK Outcome = "ok"
	// OutcomeError means the request failed before the first response byte.
	OutcomeError Outcome = "error"
	// OutcomeStreamError means a stream failed after the first byte.
	OutcomeStreamError Outcome = "stream_error"
	// OutcomeClientClosed means the caller went away before the response ended.
	OutcomeClientClosed Outcome = "client_closed"
)

// UsageSource says where the token counts in an Event came from.
type UsageSource string

// UsageSource values.
const (
	// UsageProvider means the provider reported the counts.
	UsageProvider UsageSource = "provider"
	// UsageEstimated means the gateway estimated the counts (bytes / 3.5).
	UsageEstimated UsageSource = "estimated"
	// UsageNone means no counts exist, for example when the request was rejected.
	UsageNone UsageSource = "none"
)

// Trace is the request and response payload of a traced request.
// Event.Trace is nil unless tracing is enabled for the scope and zero_retention
// is false (WI-29). The pipeline treats it as the first thing to shed under
// load and never passes it to the rollup path.
type Trace struct {
	Request  []byte
	Response []byte
}

// Event is one finished request. Apart from the optional Trace, it has no
// field that can hold a prompt, a completion, a header value or a credential,
// by construction.
type Event struct {
	TraceID      string
	Time         time.Time // request start, UTC
	Surface      canonical.Surface
	OrgID        string
	KeyID        string
	UserID       string
	TeamID       string
	ProviderSlug string // for example "ollama"
	Model        string // provider-local model name as the caller sent it, for example "llama3.2"
	Stream       bool
	Status       int // HTTP status sent; 0 when none (client closed before any byte)
	Outcome      Outcome
	ErrorKind    string // gwerr.Kind, or a gateway code; "" on success
	// LimitRejected marks a request the gateway's own rate, parallel or budget
	// limits refused. An upstream 429 is not one.
	LimitRejected bool
	Usage         canonical.Usage
	UsageSource   UsageSource
	CostNanoUSD   int64 // cost of the request in nano-USD; 0 when unpriced or free (see Priced)
	Priced        bool  // true when the model had a price, so CostNanoUSD == 0 means free
	Latency       time.Duration
	TTFB          time.Duration     // streams: time to first byte written; else 0
	Tags          map[string]string // from x-gw-metadata
	Attempts      int               // upstream tries, retries included; 0 when none was made
	Fallbacks     int               // distinct targets tried minus one
	// RouteReason is why a headroom config picked: budget_saver, commitment,
	// room or weights. "" for every other strategy.
	RouteReason string
	Trace       *Trace // optional payload; nil unless tracing is on for the scope
}

// Sink receives events. Emit must never block the caller and must not retain
// Tags beyond the call without copying.
type Sink interface{ Emit(Event) }

// NopSink drops every event.
type NopSink struct{}

// Emit drops ev.
func (NopSink) Emit(Event) {}
