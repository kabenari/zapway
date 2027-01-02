package dataplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
)

// TagSource is the usage-event tag that says where a request the gateway made
// itself came from; SourcePlayground is its value for the admin playground.
const (
	TagSource        = "gw.source"
	SourcePlayground = "playground"
)

// playgroundIDPrefix starts the id of the identity built for a config run. It
// names the rate-limit bucket of one admin and is never written to usage.
const playgroundIDPrefix = "playground:"

// Errors RunPlayground returns before anything is written.
var (
	// ErrPlaygroundIdentity means not exactly one of KeyID and ConfigID is set.
	ErrPlaygroundIdentity = errors.New("dataplane: a playground run takes a key or a config")
	// ErrKeyNotFound means the org has no key with that id.
	ErrKeyNotFound = errors.New("dataplane: key not found")
	// ErrKeyInactive means the key is disabled or expired.
	ErrKeyInactive = errors.New("dataplane: key is disabled or expired")
	// ErrConfigNotFound means the org has no config with that id.
	ErrConfigNotFound = errors.New("dataplane: config not found")
)

// PlaygroundRequest is one playground run. Exactly one of KeyID and ConfigID is
// set.
type PlaygroundRequest struct {
	OrgID, UserID   string // the acting admin
	KeyID, ConfigID string
	Metadata        map[string]string // as x-gw-metadata would carry it
	Chat            *canonical.ChatRequest
	// Embeddings is the raw /v1/embeddings body. When set, Chat is ignored and
	// the reply is that endpoint's JSON, not a stream.
	Embeddings []byte
	TraceID    string
}

// RunPlayground runs r through the data plane's chat pipeline without a bearer
// token and writes the response to w: a stream for Chat, JSON for Embeddings. A rejection before
// the first byte is written with the data plane's status and error body. It
// returns the finished usage event, which has also been emitted.
//
// A key run is that key: its policy, budgets, rate limits and config. A config
// run has no key, so only the org's policy and budgets apply, rate limits are
// counted per admin, and usage records the admin with no key.
//
// Only the admin plane calls this. The data-plane listener has no way to reach
// it, so there is still no per-request config override there.
func (g *Gateway) RunPlayground(ctx context.Context, w http.ResponseWriter, r PlaygroundRequest) (telemetry.Event, error) {
	h := g.chat
	start := h.now()
	snap := h.snaps.Current()

	if (r.KeyID == "") == (r.ConfigID == "") {
		return telemetry.Event{}, ErrPlaygroundIdentity
	}
	var key *snapshot.Key
	if r.KeyID != "" {
		k, ok := snap.KeyByID(r.KeyID)
		if !ok || k.OrgID != r.OrgID {
			return telemetry.Event{}, ErrKeyNotFound
		}
		if k.Disabled || (!k.ExpiresAt.IsZero() && !start.Before(k.ExpiresAt)) {
			return telemetry.Event{}, ErrKeyInactive
		}
		key = k
	} else {
		cfg, ok := snap.Config(r.ConfigID)
		if !ok || cfg.OrgID != r.OrgID {
			return telemetry.Event{}, ErrConfigNotFound
		}
		key = &snapshot.Key{ID: playgroundIDPrefix + r.UserID, OrgID: r.OrgID, ConfigID: r.ConfigID}
	}

	if why := blocked(snap, key); why != nil {
		return telemetry.Event{}, &BlockedError{Status: why.Status, Code: why.Code, Message: why.Message}
	}

	// The pipeline reads only the context and headers of the request.
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", http.NoBody)
	if err != nil {
		return telemetry.Event{}, err
	}
	var req canonical.ChatRequest
	surface := canonical.SurfaceEmbeddings
	if r.Embeddings == nil {
		req, surface = *r.Chat, canonical.SurfaceChatCompletions
		req.Stream = true
	} else {
		hr.Body = io.NopCloser(bytes.NewReader(r.Embeddings))
		if len(r.Metadata) > 0 {
			m, _ := json.Marshal(r.Metadata)
			hr.Header.Set(headerMetadata, string(m))
		}
	}

	c := &call{h: h, w: asStatusWriter(w), r: hr, ri: &reqInfo{}, start: start, source: SourcePlayground}
	c.ev = telemetry.Event{
		TraceID:     r.TraceID,
		Time:        start.UTC(),
		Surface:     surface,
		Stream:      r.Embeddings == nil,
		Outcome:     telemetry.OutcomeError,
		UsageSource: telemetry.UsageNone,
		OrgID:       r.OrgID,
	}
	if r.KeyID != "" {
		c.ev.KeyID, c.ev.UserID, c.ev.TeamID = key.ID, key.UserID, key.TeamID
	} else {
		c.ev.UserID = r.UserID
	}

	func() {
		defer c.finish()
		var eff *policy.Effective
		var err error
		if r.KeyID != "" {
			eff, err = h.policy.Resolve(snap, key)
		} else {
			eff, err = h.policy.ResolveUncached(snap, key)
		}
		if err != nil {
			c.policyInvalid(key, err)
			return
		}
		// A config run has no key, so it has no key limits to state.
		if r.KeyID != "" && !eff.Complete() {
			c.reject(errKeyLimitsMissing)
			return
		}
		if !c.acquire(key, eff) {
			return
		}
		c.startCapture(eff)
		if r.Embeddings != nil {
			if err := checkMetadataLimits(r.Metadata); err != nil {
				c.invalidMetadata(err)
				return
			}
			c.embed(snap, key, eff)
			return
		}
		// There is no client body: check and log the request as the pipeline
		// runs it. Marshalling a decoded request cannot fail.
		checked := eff.Guardrails().HasInput() || eff.RunChecks() != nil && len(eff.RunChecks().Input) > 0
		if c.capture || checked {
			raw, _ := json.Marshal(&req)
			raw, ok := c.guardInput(eff, raw)
			if !ok {
				return
			}
			if checked {
				checked, apiErr := decodeChat(raw)
				if apiErr != nil {
					c.reject(*apiErr)
					return
				}
				checked.Stream = true
				req = *checked
			}
		}
		c.setGuards(eff)
		if bad := chatLimitProblem(&req); bad != "" {
			c.reject(errInvalidRequest(bad))
			return
		}
		if err := checkMetadataLimits(r.Metadata); err != nil {
			c.invalidMetadata(err)
			return
		}
		if !c.checkTagsAndModel(eff, r.Metadata, req.Model) {
			return
		}
		c.execute(snap, key, eff, &req, r.Metadata)
	}()
	return c.ev, nil
}
