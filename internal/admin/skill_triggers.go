package admin

// Skill triggers (WI-70): the skills that run by themselves on a key.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/skilltrigger"
	"github.com/zapway/zapway/internal/store"
)

const (
	maxKeyTriggers  = 20
	maxTriggerInput = 16 << 10
	defaultInput    = "Do what your instructions say."
)

type skillTriggerDTO struct {
	ID            string     `json:"id"`
	SkillID       string     `json:"skill_id"`
	SkillName     string     `json:"skill_name"`
	Model         string     `json:"model"`
	Kind          string     `json:"kind"`
	EveryCalls    int        `json:"every_calls"`
	EveryMinutes  int        `json:"every_minutes"`
	Finding       string     `json:"finding"`
	Input         string     `json:"input"`
	MaxCostUSD    float64    `json:"max_cost_usd"`
	MinGapMinutes int        `json:"min_gap_minutes"`
	Notify        bool       `json:"notify"`
	OrgWide       bool       `json:"org_wide"`
	CreatedBy     string     `json:"created_by"`
	Calls         int64      `json:"calls"`
	NextAt        *time.Time `json:"next_at"`
	LastRunAt     *time.Time `json:"last_run_at"`
	LastRunID     string     `json:"last_run_id"`
	Note          string     `json:"note"`
}

type skillTriggerList struct {
	Data []skillTriggerDTO `json:"data"`
	// Blocked says why the caller may not add one, "" when they may.
	Blocked string `json:"blocked"`
	// SkillsAllowed is what the key's own policy says.
	SkillsAllowed *bool `json:"skills_allowed"`
}

func (a *api) engine() (*skilltrigger.Engine, error) {
	if a.triggers == nil || a.cipher == nil {
		return nil, apiError{Status: http.StatusServiceUnavailable, Code: codeUnavailable, Message: "skill triggers are not available; they need GW_MASTER_KEY"}
	}
	return a.triggers, nil
}

func optTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (a *api) toTriggerDTO(t store.SkillTrigger, names map[string]string) (skillTriggerDTO, error) {
	input, err := a.cipher.Open(t.Input, skilltrigger.InputLabel(t.ID))
	if err != nil {
		return skillTriggerDTO{}, err
	}
	return skillTriggerDTO{ID: t.ID, SkillID: t.SkillID, SkillName: names[t.SkillID], Model: t.Model, Kind: t.Kind,
		EveryCalls: t.EveryCalls, EveryMinutes: t.EveryMinutes, Finding: t.Finding, Input: string(input),
		MaxCostUSD: usd(t.MaxCostNano), MinGapMinutes: t.MinGapMinutes, Notify: t.Notify, OrgWide: t.OrgWide,
		CreatedBy: t.CreatedBy, Calls: t.Pending, NextAt: optTime(t.NextAt), LastRunAt: optTime(t.LastRunAt),
		LastRunID: t.LastRunID, Note: t.Note}, nil
}

// keyTriggers returns the key's triggers.
func (a *api) keyTriggers(ctx context.Context, keyID string) ([]store.SkillTrigger, error) {
	all, err := a.st.ListSkillTriggers(ctx)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	var out []store.SkillTrigger
	for _, t := range all {
		if t.KeyID == keyID {
			out = append(out, t)
		}
	}
	return out, nil
}

func (a *api) listSkillTriggers(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	engine, err := a.engine()
	if err != nil {
		return err
	}
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	mine, err := a.keyTriggers(ctx, k.ID)
	if err != nil {
		return err
	}
	names, err := a.skillNames(ctx)
	if err != nil {
		return err
	}
	res := skillTriggerList{Data: []skillTriggerDTO{}}
	for _, t := range mine {
		d, err := a.toTriggerDTO(t, names)
		if err != nil {
			return err
		}
		res.Data = append(res.Data, d)
	}
	if res.Blocked, err = engine.Allowed(ctx, principalFrom(ctx).User.ID, k.ID); err != nil {
		return err
	}
	p, err := a.st.GetPolicy(ctx, store.ScopeKey, k.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return mapStoreError(opRead, err)
	}
	if body, err := policy.Parse(p.Body); err == nil {
		res.SkillsAllowed = body.Skills
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

type skillTriggerRequest struct {
	SkillID       string  `json:"skill_id"`
	Model         string  `json:"model"`
	Kind          string  `json:"kind"`
	EveryCalls    int     `json:"every_calls"`
	EveryMinutes  int     `json:"every_minutes"`
	Finding       string  `json:"finding"`
	Input         string  `json:"input"`
	MaxCostUSD    float64 `json:"max_cost_usd"`
	MinGapMinutes int     `json:"min_gap_minutes"`
	Notify        bool    `json:"notify"`
	OrgWide       bool    `json:"org_wide"`
}

// trigger checks the request's own values.
func (q skillTriggerRequest) trigger(admin bool) (store.SkillTrigger, error) {
	t := store.SkillTrigger{SkillID: q.SkillID, Model: q.Model, Kind: q.Kind, Notify: q.Notify, OrgWide: q.OrgWide}
	switch q.Kind {
	case store.TriggerCalls:
		if t.EveryCalls = q.EveryCalls; t.EveryCalls < 1 || t.EveryCalls > 1_000_000_000 {
			return t, badRequest("every_calls must be between 1 and 1000000000")
		}
	case store.TriggerSchedule:
		if t.EveryMinutes = q.EveryMinutes; t.EveryMinutes < 15 || t.EveryMinutes > 44640 {
			return t, badRequest("every_minutes must be between 15 and 44640")
		}
	case store.TriggerFinding:
		if q.Finding != skilltrigger.FindingSecurity && q.Finding != skilltrigger.FindingModelWatch {
			return t, badRequest("finding must be security or model_watch")
		}
		// The checks cover the whole organisation.
		if !admin {
			return t, forbidden("only an administrator may run a skill on what a check finds")
		}
		t.Finding = q.Finding
	default:
		return t, badRequest("kind must be calls, schedule or finding")
	}
	if q.OrgWide && !admin {
		return t, forbidden("only an administrator may let a skill read the organisation's data")
	}
	if t.MinGapMinutes = q.MinGapMinutes; t.MinGapMinutes == 0 {
		t.MinGapMinutes = 5
	}
	if t.MinGapMinutes < 1 || t.MinGapMinutes > 1440 {
		return t, badRequest("min_gap_minutes must be between 1 and 1440")
	}
	cost := q.MaxCostUSD
	if cost == 0 {
		cost = 0.5
	}
	if cost < 0 || cost > 100 {
		return t, badRequest("max_cost_usd must be more than 0 and at most 100")
	}
	t.MaxCostNano = int64(cost * 1e9)
	if len(q.Input) > maxTriggerInput {
		return t, badRequest("input may be at most 16384 bytes")
	}
	return t, nil
}

func (a *api) createSkillTrigger(w http.ResponseWriter, r *http.Request) error {
	var req skillTriggerRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	ctx := r.Context()
	engine, err := a.engine()
	if err != nil {
		return err
	}
	u := principalFrom(ctx).User
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	t, err := req.trigger(u.Role == store.RoleAdmin)
	if err != nil {
		return err
	}
	if why, err := engine.Allowed(ctx, u.ID, k.ID); err != nil {
		return err
	} else if why != "" {
		return forbidden(why)
	}
	s, err := a.orgSkill(ctx, a.st, req.SkillID)
	if err != nil {
		return err
	}
	if n, err := skilltrigger.ApprovedVersion(ctx, a.st, s.ID); err != nil {
		return mapStoreError(opRead, err)
	} else if n == 0 {
		return apiError{Status: http.StatusConflict, Code: "skill_state", Message: "only a skill with an approved version can run by itself"}
	}
	if err := engine.Price(k.ID, req.Model); err != nil {
		return runError(err)
	}
	mine, err := a.keyTriggers(ctx, k.ID)
	if err != nil {
		return err
	}
	if len(mine) >= maxKeyTriggers {
		return badRequest("this key has too many skills attached")
	}
	t.ID, t.OrgID, t.KeyID, t.CreatedBy = store.NewID(store.PrefixSkillTrigger), u.OrgID, k.ID, u.ID
	if t.Kind == store.TriggerSchedule {
		t.NextAt = a.now().Add(time.Duration(t.EveryMinutes) * time.Minute)
	}
	input := req.Input
	if input == "" {
		input = defaultInput
	}
	if t.Input, err = a.cipher.Seal([]byte(input), skilltrigger.InputLabel(t.ID)); err != nil {
		return err
	}
	if t, err = a.st.CreateSkillTrigger(ctx, t); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return apiError{Status: http.StatusConflict, Code: "already_attached", Message: "this skill is already attached to the key"}
		}
		return mapStoreError(opWrite, err)
	}
	if err := engine.Refresh(ctx); err != nil {
		return mapStoreError(opRead, err)
	}
	d, err := a.toTriggerDTO(t, map[string]string{s.ID: s.Name})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, d)
	return nil
}

func (a *api) deleteSkillTrigger(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	t, err := a.st.GetSkillTrigger(ctx, r.PathValue("trigger_id"))
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if t.KeyID != k.ID {
		return notFound()
	}
	if err := a.st.DeleteSkillTrigger(ctx, t.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// putKeySkillsAllowed sets, or with null clears, what the key's own policy says
// about skills. Its other fields stay as they are.
func (a *api) putKeySkillsAllowed(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Allowed *bool `json:"allowed"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	err = a.st.InTx(ctx, func(tx store.Store) error {
		old, err := keyPolicyBody(ctx, tx, k.ID)
		if err != nil {
			return err
		}
		fields := map[string]json.RawMessage{}
		if len(old) > 0 {
			if err := json.Unmarshal(old, &fields); err != nil {
				return err
			}
		}
		if parsed, err := policy.Parse(old); err != nil || !statesLimits(parsed) {
			return apiError{Status: http.StatusConflict, Code: "key_limits_missing", Message: "set the key's limits first"}
		}
		delete(fields, "skills")
		if req.Allowed != nil {
			fields["skills"], _ = json.Marshal(*req.Allowed)
		}
		body, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		if _, err := tx.UpsertPolicy(ctx, store.ScopeKey, k.ID, body); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
