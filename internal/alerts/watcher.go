package alerts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/headroom"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/store"
)

const (
	watchEvery = 30 * time.Second
	// errorWindow is the span of the error rate.
	errorWindow      = 10 * time.Minute
	errorMinRequests = 20
	errorPercent     = 25
	// recentBenchmark and newFinding are how old a thing may be and still be
	// told about for the first time.
	recentBenchmark = 10 * time.Minute
	newFinding      = 24 * time.Hour
	maxFindings     = 1000
)

// Circuits lists the providers this process sees as down; *router.Breaker
// implements it.
type Circuits interface{ Down() []router.DownProvider }

// WatcherOptions configure NewWatcher. Store and Hub are required.
type WatcherOptions struct {
	Store    store.Store
	Hub      Publisher
	Circuits Circuits         // nil: no provider_down alerts
	Now      func() time.Time // default time.Now
	Logger   *slog.Logger     // default discard
}

// Watcher publishes the alerts that nothing else raises: providers down, error
// rates, waiting policy requests, finished benchmarks, security findings and
// commitments that will not go as planned. It runs on every replica; the
// events' keys keep each one single.
type Watcher struct {
	o      WatcherOptions
	cancel context.CancelFunc
	done   chan struct{}
}

// NewWatcher returns a Watcher. It starts nothing.
func NewWatcher(o WatcherOptions) *Watcher {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Watcher{o: o}
}

// Start scans now and then every 30 seconds, until ctx ends or Stop.
func (w *Watcher) Start(ctx context.Context) {
	ctx, w.cancel = context.WithCancel(ctx)
	w.done = make(chan struct{})
	go func() {
		defer close(w.done)
		t := time.NewTicker(watchEvery)
		defer t.Stop()
		for {
			if err := w.Scan(ctx); err != nil && ctx.Err() == nil {
				w.o.Logger.Warn("alert watch failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// Stop ends the loop and waits for it.
func (w *Watcher) Stop() {
	if w.cancel != nil {
		w.cancel()
		<-w.done
	}
}

// Scan publishes what is happening now. Only what some channel chose is read,
// paused channels included, so that a problem does not end by being ignored.
func (w *Watcher) Scan(ctx context.Context) error {
	channels, err := w.o.Store.ListAlertChannels(ctx)
	if err != nil {
		return fmt.Errorf("list alert channels: %w", err)
	}
	chosen := map[string]map[string]bool{} // org to kinds
	for _, c := range channels {
		if chosen[c.OrgID] == nil {
			chosen[c.OrgID] = map[string]bool{}
		}
		for _, k := range c.Kinds {
			chosen[c.OrgID][k] = true
		}
	}
	var errs []error
	for org, kinds := range chosen {
		for kind, scan := range map[string]func(context.Context, string) error{
			KindProviderDown: w.providers, KindErrorRate: w.errorRates, KindPolicyRequest: w.requests,
			KindBenchmark: w.benchmarks, KindSecurity: w.findings, KindCommitment: w.commitments,
		} {
			if kinds[kind] && ctx.Err() == nil {
				if err := scan(ctx, org); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", kind, err))
				}
			}
		}
	}
	return errors.Join(errs...)
}

func (w *Watcher) providers(ctx context.Context, orgID string) error {
	if w.o.Circuits == nil {
		return nil
	}
	var errs []error
	for _, d := range w.o.Circuits.Down() {
		if d.OrgID != orgID {
			continue
		}
		// A provider or model taken out of use is not down.
		p, err := w.o.Store.GetProvider(ctx, d.ProviderID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !p.Enabled) {
			continue
		}
		if err != nil {
			return err
		}
		models, err := w.o.Store.ListModels(ctx, p.ID)
		if err != nil {
			return err
		}
		var failing []string
		for _, m := range models {
			if m.Enabled && slices.Contains(d.Models, m.UpstreamID) {
				failing = append(failing, m.UpstreamID)
			}
		}
		if len(failing) == 0 {
			continue
		}
		slices.Sort(failing)
		errs = append(errs, w.o.Hub.Publish(ctx, Event{Key: "provider_down:" + p.ID, Kind: KindProviderDown, OrgID: orgID,
			Title: "provider " + p.Slug + " down", Severity: SeverityCritical, Lasting: true,
			Text: fmt.Sprintf("Provider %s is down: requests to %s have been failing since %s.", p.Slug,
				strings.Join(failing, ", "), d.Since.UTC().Format("2006-01-02 15:04 UTC")),
			Body: map[string]any{"provider": p.Slug, "models": failing, "since": d.Since.UTC()}}))
	}
	return errors.Join(errs...)
}

func (w *Watcher) errorRates(ctx context.Context, orgID string) error {
	keys, err := w.o.Store.ListVirtualKeys(ctx, orgID)
	if err != nil {
		return err
	}
	ours := map[string]bool{}
	for _, k := range keys {
		ours[k.ID] = true
	}
	now := w.o.Now().UTC()
	rows, err := w.o.Store.ListUsageRollups(ctx, store.RollupFilter{Granularity: store.GranularityMinute,
		From: now.Add(-errorWindow), To: now.Add(time.Minute)})
	if err != nil {
		return err
	}
	total, failed := map[string]int64{}, map[string]int64{}
	for _, r := range rows {
		// The rows with a tag repeat the totals.
		if r.Tag != "" || r.Provider == "" || !ours[r.KeyID] {
			continue
		}
		total[r.Provider] += r.Requests
		if r.Status >= 500 {
			failed[r.Provider] += r.Requests
		}
	}
	var errs []error
	for provider, n := range total {
		bad := failed[provider]
		if n < errorMinRequests || bad*100 < n*errorPercent {
			continue
		}
		errs = append(errs, w.o.Hub.Publish(ctx, Event{Key: "error_rate:" + provider, Kind: KindErrorRate, OrgID: orgID,
			Title: "provider " + provider + " error rate", Severity: SeverityWarning, Lasting: true,
			Text: fmt.Sprintf("Provider %s is failing: %d of %d requests (%d%%) in the last 10 minutes ended in a server error.",
				provider, bad, n, bad*100/n),
			Body: map[string]any{"provider": provider, "requests": n, "server_errors": bad}}))
	}
	return errors.Join(errs...)
}

// keyName names a key and says which team it is in.
func (w *Watcher) keyName(ctx context.Context, id string) (string, string, error) {
	k, err := w.o.Store.GetVirtualKey(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return id, "", nil
	}
	if err != nil {
		return "", "", err
	}
	team := ""
	if k.TeamID != nil {
		team = *k.TeamID
	}
	return k.Name, team, nil
}

func (w *Watcher) requests(ctx context.Context, orgID string) error {
	list, err := w.o.Store.ListPolicyRequests(ctx, orgID)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range list {
		if r.Status != store.RequestPending {
			continue
		}
		name, team, err := w.keyName(ctx, r.KeyID)
		if err != nil {
			return err
		}
		errs = append(errs, w.o.Hub.Publish(ctx, Event{Key: "policy_request:" + r.ID, Kind: KindPolicyRequest, OrgID: orgID,
			TeamID: team, Title: "policy request waiting", Severity: SeverityInfo, Lasting: true,
			Text: fmt.Sprintf("A request to change the limit policy of key %q is waiting for a decision.", clean(name)),
			Body: map[string]any{"request_id": r.ID, "key_id": r.KeyID}}))
	}
	return errors.Join(errs...)
}

func (w *Watcher) benchmarks(ctx context.Context, orgID string) error {
	list, err := w.o.Store.ListBenchmarks(ctx, orgID)
	if err != nil {
		return err
	}
	var errs []error
	for _, b := range list {
		ended := b.Status == store.BenchmarkDone || b.Status == store.BenchmarkPartial || b.Status == store.BenchmarkFailed
		if !ended || b.FinishedAt.IsZero() || w.o.Now().Sub(b.FinishedAt) > recentBenchmark {
			continue
		}
		errs = append(errs, w.o.Hub.Publish(ctx, Event{Key: "benchmark:" + b.ID, Kind: KindBenchmark, OrgID: orgID,
			TeamID: b.TeamID, Title: "benchmark " + string(b.Status), Severity: SeverityInfo,
			Text: fmt.Sprintf("Benchmark run %s is %s. Open Benchmarks to read the result.", b.ID, b.Status),
			Body: map[string]any{"benchmark_id": b.ID, "status": b.Status}}))
	}
	return errors.Join(errs...)
}

func (w *Watcher) findings(ctx context.Context, orgID string) error {
	list, err := w.o.Store.ListSecurityFindings(ctx, orgID, store.FindingOpen, maxFindings)
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range list {
		if f.Severity == store.SeverityLow {
			continue
		}
		// One already handed to the channels, or too old to be news, only stays
		// open.
		if !f.AlertedAt.IsZero() || w.o.Now().Sub(f.FirstSeen) > newFinding {
			errs = append(errs, w.o.Hub.Seen(ctx, orgID, findingKey(f.ID)))
			continue
		}
		errs = append(errs, w.o.Hub.Publish(ctx, FindingEvent(f)))
	}
	return errors.Join(errs...)
}

func findingKey(id string) string { return "security:" + id }

// findingBody is the webhook body of a security finding.
type findingBody struct {
	Type      string    `json:"type"` // "security_finding"
	Text      string    `json:"text"`
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Severity  string    `json:"severity"`
	OrgID     string    `json:"org_id"`
	Title     string    `json:"title"`
	FirstSeen time.Time `json:"first_seen"`
}

// FindingEvent is the alert of a security finding. The security checks and the
// watch both publish it, and its key keeps it single.
func FindingEvent(f store.SecurityFinding) Event {
	severity := SeverityInfo
	switch f.Severity {
	case store.SeverityHigh:
		severity = SeverityCritical
	case store.SeverityMedium:
		severity = SeverityWarning
	}
	// Names come from users: no line breaks in a message.
	title := clean(f.Title)
	text := fmt.Sprintf("Security finding (%s): %s. See the Security page.", f.Severity, title)
	return Event{Key: findingKey(f.ID), Kind: KindSecurity, OrgID: f.OrgID, Title: "security finding: " + title,
		Severity: severity, Lasting: true, Text: text,
		Body: findingBody{Type: "security_finding", Text: text, ID: f.ID, Kind: f.Kind, Severity: string(f.Severity),
			OrgID: f.OrgID, Title: title, FirstSeen: f.FirstSeen}}
}

// commitments warns about the org's provider commitments and credits. A warning
// that stops being true is no longer published, which ends it.
func (w *Watcher) commitments(ctx context.Context, orgID string) error {
	list, err := w.o.Store.ListProviderCommitments(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range list {
		p, err := w.o.Store.GetProvider(ctx, c.ProviderID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && p.OrgID != orgID) {
			continue
		}
		if err != nil {
			return err
		}
		s, err := headroom.ReadStatus(ctx, w.o.Store, c, w.o.Now())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		money := func(nano int64) string { return "$" + pricing.FormatUSD(nano) }
		for _, warn := range s.Warnings {
			var text string
			switch warn {
			case headroom.WarnUnderUsed:
				text = "at the last 7 days' pace the commitment will not be used up"
			case headroom.WarnNearlyUsed:
				text = "90% of the credit is used"
			case headroom.WarnRunsOut:
				text = "at the last 7 days' pace the credit runs out early"
			}
			ends := c.EndsAt.UTC().Format("2006-01-02")
			errs = append(errs, w.o.Hub.Publish(ctx, Event{Key: "commitment:" + p.ID + ":" + warn, Kind: KindCommitment, OrgID: orgID,
				Title: "provider " + p.Slug + " " + string(c.Kind), Severity: SeverityWarning, Lasting: true,
				Text: fmt.Sprintf("Provider %s: %s. Estimated use is %s of %s, and it ends on %s. %s",
					p.Slug, text, money(s.UsedNanoUSD), money(c.AmountNanoUSD), ends, headroom.EstimateNote),
				Body: map[string]any{"provider": p.Slug, "kind": c.Kind, "warning": warn, "used_usd_estimate": pricing.FormatUSD(s.UsedNanoUSD),
					"amount_usd": pricing.FormatUSD(c.AmountNanoUSD), "ends_at": c.EndsAt.UTC()}}))
		}
	}
	return errors.Join(errs...)
}
