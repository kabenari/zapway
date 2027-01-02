// Package reqtypes labels, in the background, what kind of requests the
// switched-on keys send (WI-87), which changes no request, and records how
// smart configs routed theirs (WI-88). The text of a request is
// held in memory only, until it has been labelled: it is never stored, logged or
// put in an error.
package reqtypes

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/reqtypes/ask"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// Bounds of the queue and of one label call.
const (
	queueSize   = 256
	maxQueued   = 32 << 20 // bytes of the bodies waiting or being labelled
	maxSample   = 1 << 20
	workers     = 4
	callTimeout = 10 * time.Second
	writeWait   = 5 * time.Second
	// Retention is how long labels are kept.
	Retention  = 90 * 24 * time.Hour
	pruneEvery = time.Hour
	// outputAllowance is the output tokens a reservation allows for.
	outputAllowance = 256
)

// ErrCapped means today's cap has no room for another call.
var ErrCapped = errors.New("reqtypes: the daily cap is reached")

// ErrNoAnswer means the model gave no usable answer.
var ErrNoAnswer = errors.New("reqtypes: the decision model gave no usable answer")

// Gateway is what labelling needs of the data plane. *dataplane.Gateway
// implements it.
type Gateway interface {
	DecideAsKey(ctx context.Context, keyID string, body []byte) (int, []byte, telemetry.Event, bool, error)
	LabelPrice(keyID, model string) (pricing.Rates, error)
	KeyInfo(keyID string) (dataplane.KeyInfo, bool)
}

// Options configure a Worker.
type Options struct {
	Store     store.RequestTypes
	Snapshots dataplane.SnapshotSource
	Logger    *slog.Logger     // nil discards
	Now       func() time.Time // tests only; default time.Now
}

// Worker takes samples off the data plane and labels them. It implements
// dataplane.Labeller.
type Worker struct {
	timeout time.Duration // of one label call
	st      store.RequestTypes
	snaps   dataplane.SnapshotSource
	log     *slog.Logger
	now     func() time.Time
	gw      Gateway

	queue                   chan dataplane.LabelSample
	queued, dropped, capped atomic.Int64

	picks        chan dataplane.Pick
	picksDropped atomic.Int64

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New makes a Worker. Offer works at once; nothing is labelled before Start.
func New(o Options) *Worker {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Worker{st: o.Store, snaps: o.Snapshots, log: o.Logger, now: o.Now, queue: make(chan dataplane.LabelSample, queueSize), timeout: callTimeout,
		picks: make(chan dataplane.Pick, pickQueueSize)}
}

// Offer implements dataplane.Labeller. It never blocks: a body over 1 MiB, or a
// full queue, is dropped and counted.
func (w *Worker) Offer(s dataplane.LabelSample) bool {
	n := int64(len(s.Body))
	if n <= maxSample {
		if w.queued.Add(n) <= maxQueued {
			select {
			case w.queue <- s:
				return true
			default:
			}
		}
		w.queued.Add(-n)
	}
	w.dropped.Add(1)
	return false
}

// Counters are how many requests this process dropped because the queue was
// full or the body too large, and left unlabelled because of the daily cap.
func (w *Worker) Counters() (dropped, capped int64) { return w.dropped.Load(), w.capped.Load() }

// SetGateway gives the Worker the data plane it calls through. Call it before
// Start, Try or Accuracy.
func (w *Worker) SetGateway(g Gateway) { w.gw = g }

// Start runs the workers and the pruning until Stop.
func (w *Worker) Start(ctx context.Context) {
	ctx, w.cancel = context.WithCancel(ctx)
	for range workers {
		w.wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case s := <-w.queue:
					w.handle(ctx, s)
				}
			}
		})
	}
	w.wg.Go(func() { w.writePicks(ctx) })
	w.wg.Go(func() {
		t := time.NewTicker(pruneEvery)
		defer t.Stop()
		for {
			if err := w.Prune(ctx); err != nil && ctx.Err() == nil {
				w.log.Warn("request labels not pruned", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})
}

// Stop ends the workers. Samples still waiting are lost, for labels are a
// sample; picks still waiting are written.
func (w *Worker) Stop() {
	if w.cancel == nil {
		return
	}
	w.cancel()
	w.wg.Wait()
}

// Prune removes labels and route picks older than Retention.
func (w *Worker) Prune(ctx context.Context) error {
	_, err := w.st.PruneRequestTypes(ctx, w.now().Add(-Retention))
	return err
}

// handle labels one sample and releases its queued bytes. A panic is recovered
// here: the text is the caller's, and nothing else stands between it and the
// process. The panic value may hold that text, so it is not logged.
func (w *Worker) handle(ctx context.Context, s dataplane.LabelSample) {
	defer func() {
		w.queued.Add(-int64(len(s.Body)))
		if recover() != nil {
			w.log.Error("request not labelled: the worker panicked", "key_id", s.KeyID)
		}
	}()
	w.label(ctx, s)
}

// asker is what a label call needs of the settings.
type asker struct {
	orgID, payKey string
	answers       store.RequestAnswers
	capNano       int64
}

// Answer is what a text was labelled as, and what that took.
type Answer struct {
	Difficulty           string
	DifficultyConfidence float64
	Kind                 string
	KindConfidence       float64
	Model                string // the decision model that answered
	CostNanoUSD          int64
	Millis               int64
}

// call asks one model once. The reservation it takes under the daily cap is
// settled to what was billed, and given back only when nothing can have been.
// Otherwise it stays: a provider may bill a call that timed out here.
func (w *Worker) call(ctx context.Context, a asker, model, text string) (Answer, error) {
	out := Answer{Model: model}
	rates, err := w.gw.LabelPrice(a.payKey, model)
	if err != nil {
		return out, ErrNoAnswer
	}
	body, err := ask.Body(model, text, a.answers)
	if err != nil {
		return out, ErrNoAnswer
	}
	// A token is at least a byte, so this is more than the call can cost.
	reserved := rates.Cost(canonical.Usage{PromptTokens: len(body), CompletionTokens: outputAllowance})
	day := w.now().UTC().Format(time.DateOnly)
	ok, err := w.st.ReserveRequestTypeSpend(ctx, a.orgID, day, reserved, a.capNano)
	if err != nil {
		w.log.Warn("request type cap not reserved", "error", err)
		return out, ErrNoAnswer
	}
	if !ok {
		return out, ErrCapped
	}
	cctx, cancel := context.WithTimeout(ctx, w.timeout)
	start := w.now()
	status, reply, ev, unbilled, err := w.gw.DecideAsKey(cctx, a.payKey, body)
	cancel()
	out.Millis, out.CostNanoUSD = w.now().Sub(start).Milliseconds(), ev.CostNanoUSD
	if ev.CostNanoUSD > 0 || unbilled {
		sctx, done := context.WithTimeout(context.WithoutCancel(ctx), writeWait)
		defer done()
		if serr := w.st.SettleRequestTypeSpend(sctx, a.orgID, day, ev.CostNanoUSD-reserved); serr != nil {
			w.log.Warn("request type cap not settled", "error", serr)
		}
	}
	var resp canonical.DecisionResponse
	if err != nil || status != http.StatusOK || json.Unmarshal(reply, &resp) != nil || len(resp.Answers) != 2 {
		w.log.Debug("label call failed", "trace_id", ev.TraceID, "status", status, "error_kind", ev.ErrorKind)
		return out, ErrNoAnswer
	}
	var ok1, ok2 bool
	out.Difficulty, out.DifficultyConfidence, ok1 = ask.Read(resp.Answers[0], a.answers.Difficulty)
	out.Kind, out.KindConfidence, ok2 = ask.Read(resp.Answers[1], a.answers.Kinds)
	if !ok1 || !ok2 {
		return Answer{Model: model, CostNanoUSD: out.CostNanoUSD, Millis: out.Millis}, ErrNoAnswer
	}
	return out, nil
}

// label labels one sample and stores the row.
func (w *Worker) label(ctx context.Context, s dataplane.LabelSample) {
	// The settings may have changed while the sample waited.
	snap := w.snaps.Current()
	cfg := snap.RequestTypes(s.OrgID)
	key, ok := snap.KeyByID(s.KeyID)
	if cfg == nil || !ok || !cfg.Covers(key) {
		return
	}
	if info, ok := w.gw.KeyInfo(s.KeyID); !ok || info.ZeroRetention {
		return
	}
	row := store.RequestLabel{OrgID: s.OrgID, CreatedAt: s.Time, KeyID: s.KeyID, TeamID: s.TeamID,
		ServiceAccountID: s.ServiceAccountID, Provider: s.Provider, Model: s.Model, Status: store.LabelPrivate,
		InputTokens: s.InputTokens, OutputTokens: s.OutputTokens, CostNanoUSD: s.CostNanoUSD}
	if text, ok := ask.Text(s.Surface, s.Body); ok {
		a := asker{orgID: s.OrgID, payKey: cfg.PayKeyID, answers: cfg.Answers, capNano: cfg.DailyCapNanoUSD}
		got, err := w.call(ctx, a, cfg.Model, text)
		cost, millis, capped := got.CostNanoUSD, got.Millis, errors.Is(err, ErrCapped)
		if capped {
			w.capped.Add(1)
			return
		}
		if err != nil && cfg.Backup != "" && ctx.Err() == nil {
			got, err = w.call(ctx, a, cfg.Backup, text)
			cost, millis = cost+got.CostNanoUSD, millis+got.Millis
			if errors.Is(err, ErrCapped) {
				w.capped.Add(1)
			}
		}
		if err != nil && ctx.Err() != nil {
			return // stopping
		}
		row.Status, row.LabelModel, row.LabelCostNanoUSD, row.LabelMillis = store.LabelFailed, got.Model, cost, millis
		if err == nil {
			row.Status, row.Difficulty, row.DifficultyConfidence = store.LabelLabelled, got.Difficulty, got.DifficultyConfidence
			row.Kind, row.KindConfidence = got.Kind, got.KindConfidence
		}
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeWait)
	defer cancel()
	if err := w.st.AddRequestLabel(sctx, row); err != nil {
		w.log.Warn("request label not stored", "key_id", s.KeyID, "error", err)
	}
}
