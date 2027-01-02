package modelwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/zapway/zapway/internal/alerts"
	gwsettings "github.com/zapway/zapway/internal/settings"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	tick          = time.Minute
	refreshEvery  = day
	retryEvery    = time.Hour
	listTimeout   = 30 * time.Second
	feedTimeout   = time.Minute
	releaseBudget = 5 * time.Second
)

// Lister reads a provider's model list with its stored credentials. Its errors
// are shown to admins, so they never hold credentials. It returns
// provider.ErrNotSupported for a type without discovery.
type Lister func(ctx context.Context, p store.Provider) ([]provider.ModelInfo, error)

// Options configure New. Deps.Store and List are required.
type Options struct {
	Deps
	List Lister
	// Alerts takes the new problems; nil publishes none.
	Alerts alerts.Publisher
	// Transport downloads the public feed; nil means http.DefaultTransport.
	Transport http.RoundTripper
	Interval  time.Duration // default 1m
	// Enabled is asked before each scan; nil means always.
	Enabled func(ctx context.Context) bool
	Logger  *slog.Logger // default discard
}

// Worker refreshes the lists and publishes new problems.
type Worker struct {
	o      Options
	mu     sync.Mutex // serialises Scan
	cancel context.CancelFunc
	done   chan struct{}
}

// New returns a Worker. It starts nothing.
func New(o Options) *Worker {
	if o.Interval <= 0 {
		o.Interval = tick
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Worker{o: o}
}

// Start scans now and then every interval, until ctx ends or Stop. Call it once.
func (w *Worker) Start(ctx context.Context) {
	ctx, w.cancel = context.WithCancel(ctx)
	w.done = make(chan struct{})
	go func() {
		defer close(w.done)
		gwsettings.Every(ctx, w.o.Interval, gwsettings.Poll, w.o.Enabled, func() {
			if err := w.Scan(ctx); err != nil && ctx.Err() == nil {
				w.o.Logger.Warn("model watch failed", "error", err)
			}
		})
	}()
}

// Stop ends the loop and waits for work in progress.
func (w *Worker) Stop() {
	if w.cancel != nil {
		w.cancel()
		<-w.done
	}
}

// Scan reads the lists that are due, then publishes the problems not yet sent.
func (w *Worker) Scan(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	orgs, err := w.o.Store.ListOrgs(ctx)
	if err != nil {
		return err
	}
	listings, err := w.o.Store.ListModelListings(ctx)
	if err != nil {
		return err
	}
	cached := map[string]store.ModelListing{}
	for _, l := range listings {
		cached[l.Source] = l
	}
	var errs []error
	errs = append(errs, w.refreshFeed(ctx, cached[sourceFeed]))
	live := map[string]bool{sourceFeed: true}
	for _, org := range orgs {
		providers, err := w.o.Store.ListProviders(ctx, org.ID)
		if err != nil {
			return err
		}
		for _, p := range providers {
			live[p.ID] = true
			if p.Enabled && ctx.Err() == nil {
				errs = append(errs, w.refresh(ctx, p, cached[p.ID]))
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for source := range cached {
		if !live[source] {
			errs = append(errs, w.o.Store.DeleteModelListing(ctx, source))
		}
	}
	if w.o.Alerts != nil {
		for _, org := range orgs {
			errs = append(errs, w.notify(ctx, org.ID))
		}
	}
	return errors.Join(errs...)
}

// due reports whether a source tried at l.AttemptedAt is to be read again.
func (w *Worker) due(l store.ModelListing) bool {
	wait := refreshEvery
	if l.Error != "" {
		wait = retryEvery
	}
	return l.AttemptedAt.IsZero() || w.o.Now().Sub(l.AttemptedAt) >= wait
}

// refresh reads p's list when it is due. A failure keeps the last good copy and
// its date.
func (w *Worker) refresh(ctx context.Context, p store.Provider, l store.ModelListing) error {
	models, err := w.o.Store.ListModels(ctx, p.ID)
	if err != nil {
		return err
	}
	used, edited := false, false
	for _, m := range models {
		if m.Enabled {
			used = true
			edited = edited || m.UpdatedAt.After(l.AttemptedAt)
		}
	}
	fp := fingerprint(p)
	if !used || (l.Fingerprint == fp && !edited && !w.due(l)) {
		return nil
	}
	if l.Fingerprint != fp {
		l = store.ModelListing{}
	}
	l.Source, l.Fingerprint, l.AttemptedAt = p.ID, fp, w.o.Now().UTC()

	lctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	found, err := w.o.List(lctx, p)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, provider.ErrNotSupported):
		l.Unsupported, l.Error, l.FetchedAt, l.Models = true, "", time.Time{}, nil
	case err != nil:
		l.Error = err.Error()
		w.o.Logger.Warn("model list not read; the last one is kept", "provider", p.Slug, "error", err)
	case len(found) == 0:
		// An empty answer would call every model removed.
		l.Error = "The provider listed no models."
	default:
		list := make([]entry, len(found))
		for i, m := range found {
			list[i] = entry{ID: m.ID, Deprecated: m.Deprecated, ShutdownAt: m.ShutdownAt}
		}
		raw, err := json.Marshal(list)
		if err != nil {
			return err
		}
		l.Unsupported, l.Error, l.FetchedAt, l.Models = false, "", l.AttemptedAt, raw
	}
	return w.o.Store.SaveModelListing(ctx, l)
}

// refreshFeed downloads the public feed when an admin allows it and it is due.
func (w *Worker) refreshFeed(ctx context.Context, l store.ModelListing) error {
	allowed, err := feedAllowed(ctx, w.o.Store)
	if err != nil || !allowed || !w.due(l) {
		return err
	}
	l.Source, l.AttemptedAt = sourceFeed, w.o.Now().UTC()
	fctx, cancel := context.WithTimeout(ctx, feedTimeout)
	defer cancel()
	found, err := downloadFeed(fctx, w.o.Transport)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		l.Models, err = json.Marshal(found)
	}
	if err == nil {
		l.FetchedAt, l.Error = l.AttemptedAt, ""
	} else {
		l.Error = "the download failed; see the gateway log"
		w.o.Logger.Warn("retirement feed not read; the last copy is kept", "error", err)
	}
	return w.o.Store.SaveModelListing(ctx, l)
}

// message is the webhook body of one problem.
type message struct {
	Type         string   `json:"type"` // "model_alert"
	Text         string   `json:"text"`
	OrgID        string   `json:"org_id"`
	Kind         string   `json:"kind"`
	Models       []string `json:"models"`
	UpstreamID   string   `json:"upstream_id"`
	ShutdownDate string   `json:"shutdown_date,omitempty"`
}

func (w *Worker) notify(ctx context.Context, orgID string) error {
	report, err := Build(ctx, w.o.Deps, orgID)
	if err != nil {
		return err
	}
	// Without a channel nothing is claimed, so a channel added later gets all.
	wanted, err := w.o.Alerts.Wants(ctx, orgID, "", alerts.KindModelWatch)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range report.Problems {
		if ctx.Err() != nil {
			break
		}
		key := "model:" + p.key + ":" + p.Stage
		ok := false
		if wanted {
			if ok, err = w.o.Store.ClaimModelAlert(ctx, p.key, p.Stage); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if !ok {
			// The problem is still there.
			errs = append(errs, w.o.Alerts.Seen(ctx, orgID, key))
			continue
		}
		m := message{Type: "model_alert", Text: text(p), OrgID: p.OrgID, Kind: p.Kind, Models: p.Models, UpstreamID: p.UpstreamID}
		if !p.ShutdownAt.IsZero() {
			m.ShutdownDate = p.ShutdownAt.Format(time.DateOnly)
		}
		err := w.o.Alerts.Publish(ctx, alerts.Event{Key: key, Kind: alerts.KindModelWatch, OrgID: p.OrgID,
			Title: "model " + clean(p.UpstreamID) + " " + strings.ReplaceAll(p.Kind, "_", " "), Text: m.Text,
			Severity: alerts.SeverityWarning, Lasting: true, Body: m})
		if err != nil {
			errs = append(errs, err)
			// Also after a shutdown: a claim that was never sent must not stay.
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseBudget)
			if err := w.o.Store.ReleaseModelAlert(rctx, p.key, p.Stage); err != nil {
				errs = append(errs, fmt.Errorf("release: %w", err))
			}
			cancel()
		}
	}
	return errors.Join(errs...)
}

// text is the one-line form of a problem.
func text(p Problem) string {
	s := "Model alert: " + p.UpstreamID + " (set up as " + strings.Join(p.Models, ", ") + ") "
	switch p.Kind {
	case KindRemoved:
		s += "is no longer in the provider's model list"
	case KindMissingRegion:
		s += "is not offered in region " + p.Region
	case KindDuplicate:
		s += "is set up more than once on the same provider and region"
	case KindRetiring:
		switch {
		case p.ShutdownAt.IsZero():
			s += "is marked legacy by the provider"
		case p.Stage == "passed":
			s += "passed its shutdown date " + p.ShutdownAt.Format(time.DateOnly)
		default:
			s += "shuts down on " + p.ShutdownAt.Format(time.DateOnly)
		}
		if p.DateSource == FromFeed {
			s += " (date from the public feed)"
		}
	}
	if r := p.Replacement; r != nil {
		s += ". Consider " + r.UpstreamID
		if r.InputNano != nil {
			s += fmt.Sprintf(" ($%g in, $%g out per 1M tokens)", float64(*r.InputNano)/1e9, float64(*r.OutputNano)/1e9)
		} else {
			s += " (price unknown)"
		}
	}
	return clean(s) + "."
}

// clean replaces control characters, so a name cannot add lines or headers.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
