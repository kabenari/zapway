package admin

// Skill runs (WI-69). A run is queued here and done by internal/skillrun.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/skillrun"
	"github.com/zapway/zapway/internal/store"
)

// listedRuns is how many runs the history shows.
const listedRuns = 100

type skillRunDTO struct {
	ID               string     `json:"id"`
	SkillID          string     `json:"skill_id"`
	SkillName        string     `json:"skill_name"`
	Version          int        `json:"version"`
	KeyID            string     `json:"key_id"`
	Model            string     `json:"model"`
	CreatedBy        string     `json:"created_by"`
	Source           string     `json:"source"`
	TriggerID        string     `json:"trigger_id"`
	Status           string     `json:"status"`
	StopReason       string     `json:"stop_reason"`
	Cached           bool       `json:"cached"`
	ToolsUsed        []string   `json:"tools_used"`
	CostUSD          float64    `json:"cost_usd"`
	MaxCostUSD       float64    `json:"max_cost_usd"`
	PromptTokens     int        `json:"prompt_tokens"`
	CompletionTokens int        `json:"completion_tokens"`
	CreatedAt        time.Time  `json:"created_at"`
	FinishedAt       *time.Time `json:"finished_at"`
}

type skillRunStepDTO struct {
	Seq       int     `json:"seq"`
	Kind      string  `json:"kind"`
	Name      string  `json:"name"`
	Status    string  `json:"status"`
	Text      string  `json:"text"`
	Arguments string  `json:"arguments"`
	Result    string  `json:"result"`
	CostUSD   float64 `json:"cost_usd"`
	Tokens    int     `json:"tokens"`
}

type skillRunDetailDTO struct {
	Run    skillRunDTO       `json:"run"`
	Input  string            `json:"input"`
	Output string            `json:"output"`
	Steps  []skillRunStepDTO `json:"steps"`
}

func usd(nano int64) float64 { return float64(nano) / 1e9 }

func (a *api) runner() (*skillrun.Runner, error) {
	if a.skillRuns == nil {
		return nil, apiError{Status: http.StatusServiceUnavailable, Code: codeUnavailable, Message: "skill runs are not available"}
	}
	return a.skillRuns, nil
}

// runError maps a refusal of the runner.
func runError(err error) error {
	var refusal *skillrun.Refusal
	var price *dataplane.BenchmarkRefusal
	var ae apiError
	switch {
	case errors.As(err, &ae):
		return ae
	case errors.As(err, &refusal):
		status := http.StatusBadRequest
		switch refusal.Code {
		case "queue_full":
			status = http.StatusTooManyRequests
		case "master_key_not_configured":
			status = http.StatusServiceUnavailable
		}
		return apiError{Status: status, Code: refusal.Code, Message: refusal.Message}
	case errors.As(err, &price):
		return apiError{Status: http.StatusBadRequest, Code: price.Code, Message: price.Message}
	}
	return mapStoreError(opRead, err)
}

// seesRun reports whether the caller may read the run: an administrator, who
// started it, or the owner of the key that paid, unless it read the whole
// organisation's data.
func (a *api) seesRun(ctx context.Context, r store.SkillRun) (bool, error) {
	u := principalFrom(ctx).User
	switch {
	case r.OrgID != u.OrgID:
		return false, nil
	case u.Role == store.RoleAdmin || r.CreatedBy == u.ID:
		return true, nil
	case r.OrgWide:
		return false, nil
	}
	_, err := a.orgKey(ctx, a.st, r.KeyID)
	var api apiError
	if errors.As(err, &api) && api.Status == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

func (a *api) visibleRun(ctx context.Context, id string) (store.SkillRun, error) {
	r, err := a.st.GetSkillRun(ctx, id)
	if err != nil {
		return r, mapStoreError(opRead, err)
	}
	ok, err := a.seesRun(ctx, r)
	if err == nil && !ok {
		err = notFound()
	}
	return r, err
}

func (a *api) toSkillRunDTO(ctx context.Context, r store.SkillRun, names map[string]string) (skillRunDTO, error) {
	d := skillRunDTO{ID: r.ID, SkillID: r.SkillID, SkillName: names[r.SkillID], Version: r.SkillVersion, KeyID: r.KeyID,
		Model: r.Model, CreatedBy: r.CreatedBy, Source: r.Source, TriggerID: r.TriggerID, Status: string(r.Status),
		StopReason: r.StopReason, Cached: r.CachedFrom != "", ToolsUsed: []string{}, CostUSD: usd(r.CostNano),
		MaxCostUSD: usd(r.CostCapNano), PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens, CreatedAt: r.CreatedAt}
	if !r.FinishedAt.IsZero() {
		d.FinishedAt = &r.FinishedAt
	}
	steps, err := a.st.ListSkillRunSteps(ctx, r.ID)
	if err != nil {
		return d, mapStoreError(opRead, err)
	}
	for _, s := range steps {
		if s.Kind == "tool" && !slices.Contains(d.ToolsUsed, s.Name) {
			d.ToolsUsed = append(d.ToolsUsed, s.Name)
		}
	}
	return d, nil
}

func (a *api) skillNames(ctx context.Context) (map[string]string, error) {
	all, err := a.st.ListSkills(ctx, principalFrom(ctx).User.OrgID)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	names := map[string]string{}
	for _, s := range all {
		names[s.ID] = s.Name
	}
	return names, nil
}

func (a *api) listSkillRuns(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	all, err := a.st.ListSkillRuns(ctx, principalFrom(ctx).User.OrgID, 1000)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	names, err := a.skillNames(ctx)
	if err != nil {
		return err
	}
	skillID := r.URL.Query().Get("skill_id")
	out := []skillRunDTO{}
	for _, run := range all {
		if len(out) == listedRuns {
			break
		}
		if skillID != "" && run.SkillID != skillID {
			continue
		}
		ok, err := a.seesRun(ctx, run)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		d, err := a.toSkillRunDTO(ctx, run, names)
		if err != nil {
			return err
		}
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
	return nil
}

func (a *api) getSkillRun(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	runner, err := a.runner()
	if err != nil {
		return err
	}
	run, err := a.visibleRun(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	names, err := a.skillNames(ctx)
	if err != nil {
		return err
	}
	d, err := a.toSkillRunDTO(ctx, run, names)
	if err != nil {
		return err
	}
	input, output, steps, err := runner.Read(ctx, run)
	if err != nil {
		return runError(err)
	}
	res := skillRunDetailDTO{Run: d, Input: input, Output: output, Steps: []skillRunStepDTO{}}
	for _, s := range steps {
		res.Steps = append(res.Steps, skillRunStepDTO{Seq: s.Seq, Kind: s.Kind, Name: s.Name, Status: s.Status, Text: s.Detail.Text,
			Arguments: s.Detail.Arguments, Result: s.Detail.Result, CostUSD: usd(s.CostNano), Tokens: s.PromptTokens + s.CompletionTokens})
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (a *api) createSkillRun(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		SkillID    string  `json:"skill_id"`
		Version    int     `json:"version"`
		KeyID      string  `json:"key_id"`
		Model      string  `json:"model"`
		Input      string  `json:"input"`
		MaxSteps   int     `json:"max_steps"`
		MaxTokens  int     `json:"max_tokens"`
		MaxSeconds int     `json:"max_seconds"`
		MaxCostUSD float64 `json:"max_cost_usd"`
		Fresh      bool    `json:"fresh"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	runner, err := a.runner()
	if err != nil {
		return err
	}
	if req.KeyID == "" {
		return apiError{Status: http.StatusBadRequest, Code: "key_required", Message: "a run needs a virtual key to pay for it"}
	}
	if req.MaxCostUSD < 0 || req.MaxCostUSD > usd(skillrun.MaxLimits.CostNano) {
		return badRequest("max_cost_usd must be more than 0 and at most 100")
	}
	ctx := r.Context()
	u := principalFrom(ctx).User
	s, err := a.orgSkill(ctx, a.st, req.SkillID)
	if err != nil {
		return err
	}
	v, err := a.st.GetSkillVersion(ctx, s.ID, req.Version)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if !seesVersion(u, v) {
		return notFound()
	}
	k, err := a.orgKey(ctx, a.st, req.KeyID)
	if err != nil {
		return err
	}
	if v.Status != store.SkillApproved && (v.AuthorID != u.ID || k.UserID == nil || *k.UserID != u.ID) {
		return forbidden("an unapproved version is run by its author on their own key")
	}
	if err := a.mayRunAs(ctx, k.ID, ""); err != nil {
		return err
	}
	run, err := runner.Enqueue(ctx, skillrun.Request{OrgID: u.OrgID, SkillID: s.ID, Version: v.Number, KeyID: k.ID,
		Model: req.Model, CreatedBy: u.ID, OrgWide: u.Role == store.RoleAdmin, Source: skillrun.SourceManual, Input: req.Input,
		Fresh: req.Fresh, Limits: skillrun.Limits{Steps: req.MaxSteps, Tokens: req.MaxTokens, Seconds: req.MaxSeconds,
			CostNano: int64(req.MaxCostUSD * 1e9)}})
	if err != nil {
		return runError(err)
	}
	d, err := a.toSkillRunDTO(ctx, run, map[string]string{s.ID: s.Name})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, d)
	return nil
}

func (a *api) cancelSkillRun(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	runner, err := a.runner()
	if err != nil {
		return err
	}
	run, err := a.visibleRun(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	ok, err := runner.Cancel(ctx, run)
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	if !ok {
		return apiError{Status: http.StatusConflict, Code: "run_state", Message: "the run has already ended"}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *api) deleteSkillRun(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	run, err := a.visibleRun(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if run.Status == store.RunQueued || run.Status == store.RunRunning {
		return apiError{Status: http.StatusConflict, Code: "run_state", Message: "cancel the run before deleting it"}
	}
	if err := a.st.DeleteSkillRun(ctx, run.ID); err != nil {
		return mapStoreError(opWrite, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
