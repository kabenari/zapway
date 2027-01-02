// Package skilltrigger starts skill runs by themselves (WI-70): after a number
// of calls on a key, on a schedule, or when a check finds something new.
//
// It works beside the request path. A request only adds to an in-memory count
// (dataplane.CallCounter); this package moves the counts to the database,
// where they survive a restart, and queues what is due.
package skilltrigger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/modelwatch"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/skillrun"
	"github.com/zapway/zapway/internal/store"
)

// The checks a trigger may follow.
const (
	FindingSecurity   = "security"
	FindingModelWatch = "model_watch"
)

// Gateway is what triggers ask of the data plane.
type Gateway interface {
	KeyInfo(keyID string) (dataplane.KeyInfo, bool)
	SkillPrice(keyID, model string) (pricing.Rates, error)
}

// Queue takes runs; *skillrun.Runner is one.
type Queue interface {
	Enqueue(ctx context.Context, q skillrun.Request) (store.SkillRun, error)
}

// Config sets up an Engine.
type Config struct {
	Store   store.Store
	Cipher  *secrets.Cipher
	Gateway Gateway
	Queue   Queue
	Calls   *dataplane.CallCounter
	Pricing *pricing.Catalog
	// Alerts takes a notice when a run of a trigger that asks for one ends.
	Alerts   alerts.Publisher
	Logger   *slog.Logger
	Now      func() time.Time
	Interval time.Duration // default 5s
}

// Engine watches the triggers.
type Engine struct {
	c Config

	mu     sync.Mutex // serialises Tick and Flush
	cancel context.CancelFunc
	done   chan struct{}
}

// New returns an Engine. It starts nothing.
func New(c Config) *Engine {
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Interval <= 0 {
		c.Interval = 5 * time.Second
	}
	if c.Calls == nil {
		c.Calls = &dataplane.CallCounter{}
	}
	return &Engine{c: c}
}

// InputLabel binds a trigger's input to it.
func InputLabel(id string) string { return "skill_trigger:" + id + ":input" }

// SetAlerts sets where notices go. Call it before Start.
func (e *Engine) SetAlerts(p alerts.Publisher) { e.c.Alerts = p }

// Refresh makes the counter watch the keys that have a trigger on calls. Call
// it after adding one.
func (e *Engine) Refresh(ctx context.Context) error {
	all, err := e.c.Store.ListSkillTriggers(ctx)
	if err != nil {
		return err
	}
	e.watch(all)
	return nil
}

func (e *Engine) watch(all []store.SkillTrigger) {
	var keys []string
	for _, t := range all {
		if t.Kind == store.TriggerCalls {
			keys = append(keys, t.KeyID)
		}
	}
	e.c.Calls.Watch(keys)
}

// Flush stores the calls counted so far.
func (e *Engine) Flush(ctx context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.flush(ctx)
}

func (e *Engine) flush(ctx context.Context) {
	for key, n := range e.c.Calls.Take() {
		if err := e.c.Store.AddSkillTriggerCalls(ctx, key, n); err != nil {
			e.c.Logger.Error("calls were not counted for skill triggers", "key_id", key, "calls", n, "error", err.Error())
		}
	}
}

// Start checks the triggers every interval until Stop.
func (e *Engine) Start(ctx context.Context) {
	if e.c.Cipher == nil {
		return
	}
	if err := e.Refresh(ctx); err != nil {
		e.c.Logger.Error("skill triggers could not be read", "error", err.Error())
	}
	ctx, e.cancel = context.WithCancel(ctx)
	e.done = make(chan struct{})
	go func() {
		defer close(e.done)
		t := time.NewTicker(e.c.Interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				e.Tick(ctx)
			}
		}
	}()
}

// Stop ends the checks and stores the calls not yet stored.
func (e *Engine) Stop(ctx context.Context) {
	if e.cancel == nil {
		return
	}
	e.cancel()
	<-e.done
	e.Flush(ctx)
}

// Tick stores the counts and queues every trigger that is due.
func (e *Engine) Tick(ctx context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.flush(ctx)
	all, err := e.c.Store.ListSkillTriggers(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.c.Logger.Error("skill triggers could not be read", "error", err.Error())
		}
		return
	}
	e.watch(all)
	for _, t := range all {
		if err := e.check(ctx, t); err != nil && ctx.Err() == nil {
			e.c.Logger.Error("skill trigger failed", "trigger_id", t.ID, "error", err.Error())
		}
	}
}

// Price refuses a key or model no run could use, with the reason.
func (e *Engine) Price(keyID, model string) error {
	_, err := e.c.Gateway.SkillPrice(keyID, model)
	return err
}

// found is one thing a check reports.
type found struct{ id, line string }

func (e *Engine) findings(ctx context.Context, orgID, check string) ([]found, error) {
	var out []found
	switch check {
	case FindingSecurity:
		all, err := e.c.Store.ListSecurityFindings(ctx, orgID, store.FindingOpen, 100)
		if err != nil {
			return nil, err
		}
		for _, f := range all {
			out = append(out, found{f.ID, string(f.Severity) + ": " + f.Title})
		}
	case FindingModelWatch:
		report, err := modelwatch.Build(ctx, modelwatch.Deps{Store: e.c.Store, Pricing: e.c.Pricing, Now: e.c.Now}, orgID)
		if err != nil {
			return nil, err
		}
		for _, p := range report.Problems {
			if p.Kind != modelwatch.KindRetiring {
				continue
			}
			line := "retiring: " + strings.Join(p.Models, ", ")
			if !p.ShutdownAt.IsZero() {
				line += " on " + p.ShutdownAt.Format(time.DateOnly)
			}
			if p.Replacement != nil {
				line += "; suggested replacement " + p.Replacement.UpstreamID
			}
			// A new stage of the same retirement is a new finding.
			out = append(out, found{p.ProviderType + "/" + p.UpstreamID + "/" + p.Stage, line})
		}
	}
	return out, nil
}

// check queues t's run if it is due. One process wins a due trigger.
func (e *Engine) check(ctx context.Context, t store.SkillTrigger) error {
	now := e.c.Now()
	// Removing the key removes the trigger.
	if _, err := e.c.Store.GetVirtualKey(ctx, t.KeyID); errors.Is(err, store.ErrNotFound) {
		return e.c.Store.DeleteSkillTrigger(ctx, t.ID)
	} else if err != nil {
		return err
	}
	next := t
	var used int64
	var news []found
	switch t.Kind {
	case store.TriggerCalls:
		used = int64(t.EveryCalls)
		if used <= 0 || t.Pending < used {
			return nil
		}
	case store.TriggerSchedule:
		if now.Before(t.NextAt) {
			return nil
		}
		next.NextAt = now.Add(time.Duration(t.EveryMinutes) * time.Minute)
	case store.TriggerFinding:
		all, err := e.findings(ctx, t.OrgID, t.Finding)
		if err != nil {
			return err
		}
		var seen, ids []string
		_ = json.Unmarshal([]byte(t.Seen), &seen)
		for _, f := range all {
			ids = append(ids, f.id)
			if !slices.Contains(seen, f.id) {
				news = append(news, f)
			}
		}
		if len(news) == 0 {
			return nil
		}
		b, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		next.Seen = string(b)
	default:
		return nil
	}
	// A minimum gap, and one run at a time for the skill on the key.
	if !t.LastRunAt.IsZero() && now.Sub(t.LastRunAt) < time.Duration(t.MinGapMinutes)*time.Minute {
		return nil
	}
	if n, err := e.c.Store.CountUnfinishedSkillRunsFor(ctx, t.SkillID, t.KeyID); err != nil || n > 0 {
		return err
	}
	next.LastRunAt = now
	won, err := e.c.Store.ClaimSkillTrigger(ctx, next, used)
	if err != nil || !won {
		return err
	}
	run, why, err := e.queue(ctx, t, news)
	if err != nil {
		why = "the run could not be queued"
	}
	if why != "" {
		e.c.Logger.Info("skill trigger did not run", "trigger_id", t.ID, "reason", why)
	}
	if noteErr := e.c.Store.NoteSkillTrigger(ctx, t.ID, why, run.ID); noteErr != nil {
		return noteErr
	}
	return err
}

// Allowed reports why the user may not have skills run by themselves on the
// key, or "". It is asked again at every run, so removing a permission stops
// the trigger.
func (e *Engine) Allowed(ctx context.Context, userID, keyID string) (string, error) {
	u, err := e.c.Store.GetUser(ctx, userID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && u.Disabled) {
		return "whoever set this up is no longer a user", nil
	} else if err != nil {
		return "", err
	}
	info, ok := e.c.Gateway.KeyInfo(keyID)
	switch {
	case !ok:
		return "the key is disabled or expired", nil
	case info.Skills != nil && !*info.Skills:
		return "a policy of the key does not allow skills", nil
	case u.Role == store.RoleAdmin:
		return "", nil
	case u.Role != store.RoleMember:
		return "whoever set this up may no longer run skills", nil
	case info.Skills == nil:
		return "no policy of the key allows skills to run by themselves", nil
	}
	k, err := e.c.Store.GetVirtualKey(ctx, keyID)
	if err != nil {
		return "", err
	}
	if k.UserID != nil {
		if *k.UserID == u.ID {
			return "", nil
		}
	} else if k.TeamID != nil {
		teams, err := e.c.Store.ListUserTeams(ctx, u.ID)
		if err != nil {
			return "", err
		}
		for _, team := range teams {
			if team.ID == *k.TeamID {
				return "", nil
			}
		}
	}
	return "the key is no longer theirs", nil
}

// ApprovedVersion is the newest approved version of a skill, or 0.
func ApprovedVersion(ctx context.Context, st store.Store, skillID string) (int, error) {
	all, err := st.ListSkillVersions(ctx, skillID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, v := range all {
		if v.Status == store.SkillApproved {
			n = max(n, v.Number)
		}
	}
	return n, nil
}

// queue queues the run of a claimed trigger, or says why there is none.
func (e *Engine) queue(ctx context.Context, t store.SkillTrigger, news []found) (store.SkillRun, string, error) {
	var none store.SkillRun
	if why, err := e.Allowed(ctx, t.CreatedBy, t.KeyID); err != nil || why != "" {
		return none, why, err
	}
	version, err := ApprovedVersion(ctx, e.c.Store, t.SkillID)
	if err != nil {
		return none, "", err
	}
	if version == 0 {
		return none, "the skill has no approved version", nil
	}
	u, err := e.c.Store.GetUser(ctx, t.CreatedBy)
	if err != nil {
		return none, "", err
	}
	input, err := e.c.Cipher.Open(t.Input, InputLabel(t.ID))
	if err != nil {
		return none, "", err
	}
	text := string(input)
	if len(news) > 0 {
		lines := make([]string, 0, len(news))
		for _, f := range news {
			lines = append(lines, "- "+f.line)
		}
		text = fmt.Sprintf("%s\n\nNew from the %s check:\n%s", text, t.Finding, strings.Join(lines, "\n"))
		if len(text) > skillrun.MaxInput {
			text = strings.ToValidUTF8(text[:skillrun.MaxInput], "")
		}
	}
	run, err := e.c.Queue.Enqueue(ctx, skillrun.Request{OrgID: t.OrgID, SkillID: t.SkillID, Version: version, KeyID: t.KeyID,
		Model: t.Model, CreatedBy: t.CreatedBy, OrgWide: t.OrgWide && u.Role == store.RoleAdmin, Source: t.Kind,
		TriggerID: t.ID, Input: text, Limits: skillrun.Limits{CostNano: t.MaxCostNano}})
	var refused *skillrun.Refusal
	var price *dataplane.BenchmarkRefusal
	switch {
	case errors.As(err, &refused):
		return none, refused.Message, nil
	case errors.As(err, &price):
		return none, price.Message, nil
	}
	return run, "", err
}

// Finished tells the notification channels that a triggered run ended. The
// notice names the run and never carries what it read or wrote.
func (e *Engine) Finished(run store.SkillRun) {
	if run.TriggerID == "" || e.c.Alerts == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	t, err := e.c.Store.GetSkillTrigger(ctx, run.TriggerID)
	if err != nil || !t.Notify {
		return
	}
	name := run.SkillID
	if s, err := e.c.Store.GetSkill(ctx, run.SkillID); err == nil {
		name = s.Name
	}
	subject := "zapway: skill " + name + " " + string(run.Status)
	text := fmt.Sprintf("The skill %s ran on %s and is %s. Cost $%.4f. Open Skills to read the result (run %s).",
		name, run.Model, run.Status, float64(run.CostNano)/1e9, run.ID)
	teamID := ""
	if k, err := e.c.Store.GetVirtualKey(ctx, run.KeyID); err == nil && k.TeamID != nil {
		teamID = *k.TeamID
	}
	err = e.c.Alerts.Publish(ctx, alerts.Event{Key: "skill_run:" + run.ID, Kind: alerts.KindSkillRun, OrgID: run.OrgID,
		TeamID: teamID, Title: subject, Text: text, Severity: alerts.SeverityInfo, Body: map[string]any{"type": "skill_run",
			"text": text, "run_id": run.ID, "skill": name, "status": string(run.Status), "key_id": run.KeyID, "org_id": run.OrgID}})
	if err != nil {
		e.c.Logger.Warn("skill run notice not published", "run_id", run.ID, "error", err.Error())
	}
}
