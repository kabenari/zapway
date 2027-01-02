package dataplane

// The label call of smart routing (WI-88): one /v1/decisions request as the
// calling key. The user's request waits for it no longer than the config's time
// limit; the call runs on by itself for a few seconds more, so that what the
// provider bills is recorded once.

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/reqtypes/ask"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/pkg/gwerr"
)

const (
	// labelLifetime ends a label call, its backup included.
	labelLifetime = 5 * time.Second
	// maxLabelCalls is how many label calls run at once.
	maxLabelCalls = 256
)

// smartState is what smart routing keeps between requests.
type smartState struct {
	convs *conversations
	// health is the circuit breaker of label calls alone, where too slow counts
	// as a failure.
	health *router.Breaker
	picks  PickSink // nil records none
	slots  chan struct{}

	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// begin takes a slot for one label call; done gives it back.
func (s *smartState) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	select {
	case s.slots <- struct{}{}:
		s.wg.Add(1)
		return true
	default:
		return false
	}
}

func (s *smartState) done() {
	<-s.slots
	s.wg.Done()
}

// StopLabels starts no more label calls and waits for those running, which end
// within a few seconds. Call it before the usage pipeline stops.
func (g *Gateway) StopLabels() {
	s := g.chat.smart
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.wg.Wait()
}

// labelled is what asking about a request gave.
type labelled struct {
	reason               string // SmartLabelled, or why there is no label
	difficulty, kind     string
	difficultyConfidence float64
	kindConfidence       float64
	model                string // the decision model asked
	cost, millis         int64
}

// labelModel is one decision model that may be asked.
type labelModel struct {
	slug string
	leaf *router.Leaf // nil when the model is not set up
	body []byte
}

// labelTry is one call in flight. Whoever swaps reported first tells the
// breaker: the waiter that it is too slow, or the call how it ended.
type labelTry struct {
	model    labelModel
	reported atomic.Bool
}

// label asks the decision model about text, and returns by the time limit.
func (h *chatHandler) label(snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, cfg *router.Smart,
	text string, tags map[string]string) labelled {
	permitted := func(slug string) bool { return eff.CheckRequested(slug) == nil && !eff.TargetDenied(slug) }
	// A key that is not in the snapshot, as in a playground run of a config,
	// has nothing to pay with.
	if _, ok := snap.KeyByID(key.ID); !ok || !permitted(cfg.Model) {
		return labelled{reason: SmartNotAllowed}
	}
	var models []labelModel
	for _, slug := range []string{cfg.Model, cfg.Backup} {
		if slug == "" || !permitted(slug) {
			continue
		}
		m := labelModel{slug: slug}
		if model, p, ok := snap.Model(key.OrgID, slug); ok {
			m.leaf = &router.Leaf{Slug: slug, Model: model, Provider: p}
			if !h.smart.health.Allow(m.leaf) {
				continue
			}
		}
		var err error
		if m.body, err = ask.Body(slug, text, cfg.Answers); err != nil {
			return labelled{reason: SmartFailed}
		}
		models = append(models, m)
	}
	if len(models) == 0 {
		return labelled{reason: SmartSkipped}
	}
	if !h.smart.begin() {
		return labelled{reason: SmartBusy}
	}

	// The goroutine owns what it is given: it reads nothing of this request.
	own := make(map[string]string, len(tags))
	for k, v := range tags {
		own[k] = v
	}
	var current atomic.Pointer[labelTry]
	result := make(chan labelled, 1)
	keyID, answers, limit := key.ID, cfg.Answers, cfg.TimeLimit
	start := time.Now()
	go func() {
		defer h.smart.done()
		// The text is the caller's and a panic value may hold it: not logged.
		defer func() {
			if recover() != nil {
				h.log.Error("request not labelled: the label call panicked", "key_id", keyID)
				result <- labelled{reason: SmartFailed}
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), labelLifetime)
		defer cancel()
		out := labelled{reason: SmartFailed}
		for i, m := range models {
			if i > 0 && time.Since(start) >= limit {
				break
			}
			if m.leaf != nil && !h.smart.health.Admit(m.leaf) {
				continue
			}
			try := &labelTry{model: m}
			current.Store(try)
			got, attemptErr, contacted := h.decideForRoute(ctx, keyID, m, answers, own)
			got.cost += out.cost
			out = got
			if m.leaf != nil && contacted && try.reported.CompareAndSwap(false, true) {
				h.smart.health.Report(m.leaf, attemptErr)
			}
			if out.reason == SmartLabelled {
				break
			}
		}
		result <- out
	}()

	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case out := <-result:
		out.millis = time.Since(start).Milliseconds()
		return out
	case <-timer.C:
		model := cfg.Model
		if try := current.Load(); try != nil {
			model = try.model.slug
			if try.model.leaf != nil && try.reported.CompareAndSwap(false, true) {
				h.smart.health.Report(try.model.leaf, &gwerr.Error{Kind: gwerr.KindRetryable, Code: "timeout", Err: context.DeadlineExceeded})
			}
		}
		return labelled{reason: SmartSlow, model: model, millis: limit.Milliseconds()}
	}
}

// decideForRoute makes one label call. attemptErr is how the provider call
// ended, and contacted false when none was made.
func (h *chatHandler) decideForRoute(ctx context.Context, keyID string, m labelModel, answers ask.Answers,
	tags map[string]string) (out labelled, attemptErr error, contacted bool) {
	out = labelled{reason: SmartFailed, model: m.slug}
	c, rec, err := h.decision(ctx, &jobCall{keyID: keyID, source: SourceRequestTypes, judge: true, forRoute: true},
		newTraceID(), m.body, tags)
	if err != nil {
		return out, err, false
	}
	out.cost = c.ev.CostNanoUSD
	var resp canonical.DecisionResponse
	if rec.status != http.StatusOK || json.Unmarshal(rec.body.Bytes(), &resp) != nil || len(resp.Answers) != 2 {
		h.log.Debug("label call failed", "trace_id", c.ev.TraceID, "status", rec.status, "error_kind", c.ev.ErrorKind)
		return out, c.attemptErr, c.contacted
	}
	var ok1, ok2 bool
	out.difficulty, out.difficultyConfidence, ok1 = ask.Read(resp.Answers[0], answers.Difficulty)
	out.kind, out.kindConfidence, ok2 = ask.Read(resp.Answers[1], answers.Kinds)
	if ok1 && ok2 {
		out.reason = SmartLabelled
	}
	return out, nil, c.contacted
}
