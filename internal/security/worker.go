// Package security looks for abnormal behaviour and unsafe settings without AI
// (WI-48, docs/plans/SECURITY-AGENT.md phase A1).
//
// It runs beside the request path, never in it: one goroutine reads stored
// usage totals, the store and the config snapshot, and records findings. A
// second one downloads public vulnerability advisories, only while an admin
// allows it (WI-49). Nothing here makes a model call or changes a setting.
package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/settings"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

const (
	defaultInterval = 5 * time.Minute
	day             = 24 * time.Hour
	// retention is how long a finding is kept after it was last seen.
	retention = 90 * day
	// maxFindings bounds the reads used to resolve findings.
	maxFindings = 10000
)

// Snapshots gives the current config snapshot; *snapshot.Holder implements it.
type Snapshots interface{ Current() *snapshot.Snapshot }

// Options configure New. Store and Snapshots are required.
type Options struct {
	Store     store.Store
	Snapshots Snapshots
	Interval  time.Duration // default 5m
	// Enabled is asked before each check and download; nil means always.
	Enabled func(ctx context.Context) bool
	Now     func() time.Time // default time.Now
	Logger  *slog.Logger     // default discard
	// Version is the gateway's release, matched against its own advisories.
	Version string
	// Components is what the advisories are matched against; nil means
	// Components(Version).
	Components []Component
	// Transport downloads advisories; nil means http.DefaultTransport.
	Transport http.RoundTripper
	// Alerts takes each finding of medium or high severity, once, to the alert
	// channels; nil sends nothing.
	Alerts alerts.Publisher
	// WrongKeys lists the addresses that sent at least min wrong keys in the
	// last hour; nil reports none.
	WrongKeys func(min int) []WrongKeySource
	// Addresses drains the caller networks the data plane noted; nil has none.
	Addresses func() []store.KeyAddress
	// Mailer tells a key's owner it was paused; nil sends nothing.
	Mailer alerts.Mailer
	// TempDir holds a downloaded archive while it is read; "" means os.TempDir.
	TempDir string
}

// Worker runs the checks.
type Worker struct {
	o          Options
	components []Component
	mu         sync.Mutex // serialises Scan
	protecting sync.Mutex // serialises Protect
	lastScan   atomic.Int64

	cancel context.CancelFunc
	loops  sync.WaitGroup
}

// New returns a Worker. It starts nothing.
func New(o Options) *Worker {
	if o.Interval <= 0 {
		o.Interval = defaultInterval
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	w := &Worker{o: o, components: o.Components}
	if w.components == nil {
		w.components = Components(o.Version)
	}
	return w
}

// Start scans now and then every interval, and downloads advisories when
// allowed and due, until ctx ends or Stop. Call it once.
func (w *Worker) Start(ctx context.Context) {
	ctx, w.cancel = context.WithCancel(ctx)
	every := func(d time.Duration, what string, run func() error) {
		w.loops.Go(func() {
			settings.Every(ctx, d, settings.Poll, w.o.Enabled, func() {
				if err := run(); err != nil && ctx.Err() == nil {
					w.o.Logger.Error(what+" failed", "error", err)
				}
			})
		})
	}
	every(w.o.Interval, "security checks", func() error { return w.Scan(ctx) })
	every(protectEvery, "auto-protect", func() error { return w.Protect(ctx) })
	every(refreshTick, "advisory download", func() error {
		fetched, err := w.Refresh(ctx)
		if fetched {
			// Show what the new copy says at once.
			err = errors.Join(err, w.Scan(ctx))
		}
		return err
	})
}

// Stop ends the loops and waits for work in progress.
func (w *Worker) Stop() {
	if w.cancel == nil {
		return
	}
	w.cancel()
	w.loops.Wait()
}

// ComponentCount is how many parts of the gateway are matched against
// advisories.
func (w *Worker) ComponentCount() int { return len(w.components) }

// LastScan is when the last complete scan started; zero before the first.
func (w *Worker) LastScan() time.Time {
	ns := w.lastScan.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

// Scan runs every check once and records what it finds.
func (w *Worker) Scan(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.o.Now().UTC()

	rows, err := w.o.Store.ListHourlyUsage(ctx, evaluateFrom(now).Add(-baselineSpan), now.Add(time.Hour))
	if err != nil {
		return err
	}
	usage := bySeries(rows)
	orgs, err := w.o.Store.ListOrgs(ctx)
	if err != nil {
		return err
	}
	vulnerable, err := w.vulnerabilities(ctx, now)
	if err != nil {
		return err
	}
	var errs []error
	for i, org := range orgs {
		extra := vulnerable
		if i == 0 {
			// Wrong keys belong to no org: the first one hears of them.
			extra = append(w.wrongKeys(now), vulnerable...)
		}
		if err := w.scanOrg(ctx, org.ID, usage, extra, now); err != nil {
			errs = append(errs, fmt.Errorf("org %s: %w", org.ID, err))
		}
		if err := w.send(ctx, org.ID, now); err != nil {
			errs = append(errs, fmt.Errorf("org %s alerts: %w", org.ID, err))
		}
	}
	if err := w.o.Store.PruneSecurityFindings(ctx, now.Add(-retention)); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	w.lastScan.Store(now.UnixNano())
	return nil
}

func (w *Worker) scanOrg(ctx context.Context, orgID string, usage map[string]series, vulnerable []finding, now time.Time) error {
	keys, err := w.o.Store.ListVirtualKeys(ctx, orgID)
	if err != nil {
		return err
	}
	var found []finding
	for _, k := range keys {
		found = append(found, behaviour(k, usage[k.ID], now)...)
	}
	state, err := w.settings(ctx, orgID, keys, usage, now)
	if err != nil {
		return err
	}
	found = append(append(found, state...), vulnerable...)

	current := map[string]bool{}
	for _, f := range found {
		current[f.dedup] = true
		detail, err := json.Marshal(f.detail)
		if err != nil {
			return err
		}
		if err := w.o.Store.SaveSecurityFinding(ctx, store.SecurityFinding{
			OrgID: orgID, DedupKey: f.dedup, Kind: f.kind, Severity: f.severity,
			SubjectType: f.subjectType, SubjectID: f.subjectID, Title: f.title,
			Detail: detail, FirstSeen: f.seen, LastSeen: f.seen,
		}); err != nil {
			return err
		}
	}
	// A settings problem or vulnerable version that is gone is resolved. Behaviour findings are
	// events and stay until an admin dismisses them.
	return w.resolve(ctx, orgID, current, isSetting)
}

// resolve marks as resolved the open findings of the kinds owned reports that
// are not current.
func (w *Worker) resolve(ctx context.Context, orgID string, current map[string]bool, owned func(kind string) bool) error {
	open, err := w.o.Store.ListSecurityFindings(ctx, orgID, store.FindingOpen, maxFindings)
	if err != nil {
		return err
	}
	for _, f := range open {
		if owned(f.Kind) && !current[f.DedupKey] {
			if err := w.o.Store.ResolveSecurityFinding(ctx, orgID, f.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// finding is one result of a check.
type finding struct {
	kind                   string
	severity               store.Severity
	subjectType, subjectID string
	dedup, title           string
	detail                 map[string]any
	seen                   time.Time // the hour it happened, or now for a setting
}
