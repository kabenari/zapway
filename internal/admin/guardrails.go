package admin

// Named guardrails (WI-78): content rules, or an outside check (WI-79, in
// guardchecks.go), that an admin switches on and aims at the org, a limit
// policy, a team or a key. The data plane reads them from the snapshot. Neither
// rules nor tried text is ever logged or audited.

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

const (
	maxGuardrails       = 100 // per org
	maxGuardrailTargets = 500
	maxGuardrailTryText = 64 << 10
	guardrailHitDays    = 7
	maxGuardrailHitDays = 90
)

type guardrailTargetInput struct {
	Scope string `json:"scope"`
	// ScopeID may be left out for the org.
	ScopeID string `json:"scope_id"`
}

type guardrailTargetDTO struct {
	Scope   string `json:"scope"`
	ScopeID string `json:"scope_id"`
	Name    string `json:"name"`
}

type guardrailDTO struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Template string          `json:"template"`
	Rules    json.RawMessage `json:"rules"`
	// Check, Receiver (who gets the text) and SecretsSet (the names of the
	// stored secrets) are set for an outside check, whose rules are empty.
	Check      *guardcheck.Check    `json:"check,omitempty"`
	Receiver   string               `json:"receiver,omitempty"`
	SecretsSet []string             `json:"secrets_set,omitempty"`
	Enabled    bool                 `json:"enabled"`
	Targets    []guardrailTargetDTO `json:"targets"`
	// Hits7d counts the requests it matched in the last seven days.
	Hits7d    int64     `json:"hits_7d"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type targetKey struct {
	scope store.GuardrailScope
	id    string
}

// targetNames is the name of everything in the caller's org that a guardrail
// can be aimed at.
func targetNames(ctx context.Context, st store.Store) (map[targetKey]string, error) {
	orgID := principalFrom(ctx).User.OrgID
	org, err := st.GetOrg(ctx, orgID)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	out := map[targetKey]string{{store.GuardrailOrg, orgID}: org.Name}
	policies, err := st.ListLimitPolicies(ctx, orgID)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	for _, p := range policies {
		out[targetKey{store.GuardrailPolicy, p.ID}] = p.Name
	}
	teams, err := st.ListTeams(ctx, orgID)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	for _, t := range teams {
		out[targetKey{store.GuardrailTeam, t.ID}] = t.Name
	}
	keys, err := st.ListVirtualKeys(ctx, orgID)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	for _, k := range keys {
		out[targetKey{store.GuardrailKey, k.ID}] = k.Name
	}
	return out, nil
}

// orgGuardrails lists the caller's org's guardrails, oldest first.
func orgGuardrails(ctx context.Context, st store.Store) ([]store.Guardrail, error) {
	all, err := st.ListGuardrails(ctx)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	org := principalFrom(ctx).User.OrgID
	return slices.DeleteFunc(all, func(g store.Guardrail) bool { return g.OrgID != org }), nil
}

func orgGuardrail(ctx context.Context, st store.Store, id string) (store.Guardrail, error) {
	g, err := st.GetGuardrail(ctx, id)
	if err != nil {
		return g, mapStoreError(opRead, err)
	}
	if g.OrgID != principalFrom(ctx).User.OrgID {
		return store.Guardrail{}, notFound()
	}
	return g, nil
}

// hitsSince is the start of the first of the last days days, in UTC.
func (a *api) hitsSince(days int) time.Time {
	return a.now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-days)
}

// guardrailDTOs renders guardrails with their targets and recent hit counts.
func (a *api) guardrailDTOs(ctx context.Context, st store.Store, list []store.Guardrail) ([]guardrailDTO, error) {
	targets, err := st.ListGuardrailTargets(ctx)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	names, err := targetNames(ctx, st)
	if err != nil {
		return nil, err
	}
	hits, err := st.SumGuardrailHits(ctx, principalFrom(ctx).User.OrgID, a.hitsSince(guardrailHitDays))
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	out := make([]guardrailDTO, len(list))
	for i, g := range list {
		out[i] = guardrailDTO{ID: g.ID, Name: g.Name, Template: g.Template, Rules: g.Rules, Enabled: g.Enabled,
			Targets: []guardrailTargetDTO{}, Hits7d: hits[g.ID], CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt}
		if g.Check != nil {
			c, sec, _ := a.storedSecrets(g)
			out[i].Check, out[i].Receiver, out[i].SecretsSet = &c, c.Receiver(), slices.Sorted(maps.Keys(sec))
		}
		for _, t := range targets {
			if name, ok := names[targetKey{t.Scope, t.ScopeID}]; ok && t.GuardrailID == g.ID {
				out[i].Targets = append(out[i].Targets, guardrailTargetDTO{Scope: string(t.Scope), ScopeID: t.ScopeID, Name: name})
			}
		}
	}
	return out, nil
}

// writeGuardrail answers with one guardrail.
func (a *api) writeGuardrail(w http.ResponseWriter, ctx context.Context, status int, g store.Guardrail) error {
	out, err := a.guardrailDTOs(ctx, a.st, []store.Guardrail{g})
	if err != nil {
		return err
	}
	writeJSON(w, status, out[0])
	return nil
}

func (a *api) listGuardrailTemplates(w http.ResponseWriter, _ *http.Request) error {
	writeJSON(w, http.StatusOK, map[string]any{"data": guardrails.Templates()})
	return nil
}

func (a *api) listGuardrails(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	items, err := orgGuardrails(ctx, a.st)
	if err != nil {
		return err
	}
	dtos, err := a.guardrailDTOs(ctx, a.st, items)
	if err != nil {
		return err
	}
	page, err := paginate(dtos, func(g guardrailDTO) string { return g.ID }, r.URL.Query(),
		func(g guardrailDTO) any { return g })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (a *api) getGuardrail(w http.ResponseWriter, r *http.Request) error {
	g, err := orgGuardrail(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.writeGuardrail(w, r.Context(), http.StatusOK, g)
}

// parseGuardrailRules checks a rule list. The message never repeats rule text.
func parseGuardrailRules(raw json.RawMessage) ([]guardrails.Rule, error) {
	rules, err := guardrails.Parse(raw)
	var bad *guardrails.Error
	switch {
	case errors.As(err, &bad) && bad.Index >= 0:
		return nil, badRequest("rule " + strconv.Itoa(bad.Index+1) + ": " + bad.Reason)
	case errors.As(err, &bad):
		return nil, badRequest("rules: " + bad.Reason)
	case len(rules) == 0:
		return nil, badRequest("rules must list at least one rule")
	}
	return rules, nil
}

func checkGuardrailName(name string) error {
	if strings.TrimSpace(name) == "" || !validLabel(name, maxLabelLen) {
		return badRequest("name must be 1 to 120 characters without control characters")
	}
	return nil
}

// guardrailTargets checks that every target is in the caller's org.
func guardrailTargets(ctx context.Context, st store.Store, id string, in []guardrailTargetInput) ([]store.GuardrailTarget, error) {
	if len(in) > maxGuardrailTargets {
		return nil, badRequest("targets may list at most 500 entries")
	}
	names, err := targetNames(ctx, st)
	if err != nil {
		return nil, err
	}
	out := make([]store.GuardrailTarget, 0, len(in))
	for _, t := range in {
		scope, scopeID := store.GuardrailScope(t.Scope), t.ScopeID
		if scope == store.GuardrailOrg && scopeID == "" {
			scopeID = principalFrom(ctx).User.OrgID
		}
		if _, ok := names[targetKey{scope, scopeID}]; !ok {
			return nil, invalidReference("targets does not refer to an existing org, policy, team or key")
		}
		if target := (store.GuardrailTarget{GuardrailID: id, Scope: scope, ScopeID: scopeID}); !slices.Contains(out, target) {
			out = append(out, target)
		}
	}
	return out, nil
}

// createGuardrail stores a guardrail switched off.
func (a *api) createGuardrail(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name     string                    `json:"name"`
		Template string                    `json:"template"`
		Rules    json.RawMessage           `json:"rules"`
		Check    json.RawMessage           `json:"check"`
		Secrets  map[string]secrets.Secret `json:"secrets"`
		Targets  []guardrailTargetInput    `json:"targets"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkGuardrailName(req.Name); err != nil {
		return err
	}
	if !guardrails.KnownTemplate(req.Template) {
		return badRequest("template must be custom or the id of a ready-made guardrail")
	}
	switch {
	case req.Check == nil && req.Secrets != nil:
		return badRequest("secrets belong to a check")
	case req.Check == nil:
		if _, err := parseGuardrailRules(req.Rules); err != nil {
			return err
		}
	case req.Rules != nil:
		return badRequest("a guardrail has rules or a check, not both")
	case req.Template != guardrails.TemplateCustom:
		return badRequest("template must be custom for a check")
	}
	ctx := r.Context()
	var out store.Guardrail
	err := a.st.InTx(ctx, func(tx store.Store) error {
		have, err := orgGuardrails(ctx, tx)
		if err != nil {
			return err
		}
		if len(have) >= maxGuardrails {
			return apiError{Status: http.StatusConflict, Code: codeConflict, Message: "an organisation may have at most 100 guardrails"}
		}
		g := store.Guardrail{ID: store.NewID(store.PrefixGuardrail), OrgID: principalFrom(ctx).User.OrgID,
			Name: req.Name, Template: req.Template, Rules: req.Rules}
		targets, err := guardrailTargets(ctx, tx, g.ID, req.Targets)
		if err != nil {
			return err
		}
		if req.Check != nil {
			if err := a.setCheck(ctx, tx, &g, req.Check, req.Secrets); err != nil {
				return err
			}
		}
		if out, err = tx.CreateGuardrail(ctx, g); err != nil {
			return mapStoreError(opWrite, err)
		}
		if err := tx.SetGuardrailTargets(ctx, out.ID, targets); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return a.writeGuardrail(w, ctx, http.StatusCreated, out)
}

// updateGuardrail changes the fields sent; targets replaces the whole list.
func (a *api) updateGuardrail(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name  *string         `json:"name"`
		Rules json.RawMessage `json:"rules"`
		Check json.RawMessage `json:"check"`
		// Secrets are write-only; a name with "" removes that secret.
		Secrets map[string]secrets.Secret `json:"secrets"`
		Enabled *bool                     `json:"enabled"`
		Targets *[]guardrailTargetInput   `json:"targets"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Name != nil {
		if err := checkGuardrailName(*req.Name); err != nil {
			return err
		}
	}
	if req.Rules != nil {
		if _, err := parseGuardrailRules(req.Rules); err != nil {
			return err
		}
	}
	ctx := r.Context()
	var out store.Guardrail
	err := a.st.InTx(ctx, func(tx store.Store) error {
		g, err := orgGuardrail(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if req.Name != nil {
			g.Name = *req.Name
		}
		// A guardrail keeps its sort: rules or a check.
		switch {
		case g.Check == nil && (req.Check != nil || req.Secrets != nil):
			return badRequest("this guardrail has rules, not a check")
		case g.Check != nil && req.Rules != nil:
			return badRequest("this guardrail has a check, not rules")
		case req.Check != nil || req.Secrets != nil:
			if err := a.setCheck(ctx, tx, &g, req.Check, req.Secrets); err != nil {
				return err
			}
		case req.Rules != nil:
			g.Rules = req.Rules
		}
		if req.Enabled != nil {
			g.Enabled = *req.Enabled
		}
		if req.Targets != nil {
			targets, err := guardrailTargets(ctx, tx, g.ID, *req.Targets)
			if err != nil {
				return err
			}
			if err := tx.SetGuardrailTargets(ctx, g.ID, targets); err != nil {
				return mapStoreError(opWrite, err)
			}
		}
		if out, err = tx.UpdateGuardrail(ctx, g); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return a.writeGuardrail(w, ctx, http.StatusOK, out)
}

func (a *api) deleteGuardrail(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	g, err := orgGuardrail(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteGuardrail(ctx, g.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type guardrailMatchDTO struct {
	Rule    string `json:"rule"`
	Action  string `json:"action"`
	Matches int    `json:"matches"`
}

type guardrailTryDTO struct {
	// Verdict is allowed, recorded, hidden, blocked or, for a check, failed.
	Verdict string `json:"verdict"`
	// Reason says why a check failed, as a fixed phrase.
	Reason string `json:"reason,omitempty"`
	// Text is the text with the masks in place, for hidden only.
	Text    string              `json:"text"`
	Matches []guardrailMatchDTO `json:"matches"`
}

// tryGuardrail runs rules or a check over sample text as live traffic would.
// Nothing is stored or logged.
func (a *api) tryGuardrail(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Rules   json.RawMessage           `json:"rules"`
		Check   json.RawMessage           `json:"check"`
		Secrets map[string]secrets.Secret `json:"secrets"`
		// GuardrailID reuses that guardrail's stored secrets.
		GuardrailID string `json:"guardrail_id"`
		Direction   string `json:"direction"`
		Text        string `json:"text"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Direction != "input" && req.Direction != "output" {
		return badRequest("direction must be input or output")
	}
	if len(req.Text) > maxGuardrailTryText {
		return badRequest("text may be at most 64 KiB")
	}
	if req.Check != nil {
		if req.Rules != nil {
			return badRequest("try rules or a check, not both")
		}
		return a.tryCheck(w, r, req.Check, req.Secrets, req.GuardrailID, req.Direction, req.Text)
	}
	rules, err := parseGuardrailRules(req.Rules)
	if err != nil {
		return err
	}
	out, err := tryRules(guardrails.NewSet(rules), req.Direction == "input", req.Text)
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// tryRules puts text in a chat request or reply and checks it.
func tryRules(set *guardrails.Set, input bool, text string) (guardrailTryDTO, error) {
	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	type doc struct {
		Messages []message `json:"messages,omitempty"`
		Choices  []struct {
			Message message `json:"message"`
		} `json:"choices,omitempty"`
	}
	var in doc
	if input {
		in.Messages = []message{{"user", text}}
	} else {
		in.Choices = append(in.Choices, struct {
			Message message `json:"message"`
		}{message{"assistant", text}})
	}
	out := guardrailTryDTO{Verdict: "allowed", Matches: []guardrailMatchDTO{}}
	body, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	check := set.Output
	if input {
		check = set.Input
	}
	body, rep, err := check(canonical.SurfaceChatCompletions, body)
	if err != nil {
		return out, err
	}
	for _, h := range rep.Hits {
		out.Matches = append(out.Matches, guardrailMatchDTO{Rule: h.Rule, Action: string(h.Action), Matches: h.Count})
	}
	switch {
	case rep.Has(guardrails.Block):
		out.Verdict = "blocked"
	case rep.Has(guardrails.Redact):
		var got doc
		if err := json.Unmarshal(body, &got); err != nil {
			return out, err
		}
		out.Verdict = "hidden"
		switch {
		case len(got.Messages) == 1:
			out.Text = got.Messages[0].Content
		case len(got.Choices) == 1:
			out.Text = got.Choices[0].Message.Content
		}
	case rep.Has(guardrails.Audit):
		out.Verdict = "recorded"
	}
	return out, nil
}

type guardrailDayDTO struct {
	Date     string `json:"date"`
	Blocked  int64  `json:"blocked"`
	Redacted int64  `json:"redacted"`
	Recorded int64  `json:"recorded"`
	// Failed counts requests in which the check could not be completed.
	Failed int64 `json:"failed"`
}

// getGuardrailHits counts the requests a guardrail matched on each of the last
// days days.
func (a *api) getGuardrailHits(w http.ResponseWriter, r *http.Request) error {
	days := guardrailHitDays
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxGuardrailHitDays {
			return badRequest("days must be an integer from 1 to 90")
		}
		days = n
	}
	ctx := r.Context()
	g, err := orgGuardrail(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	since := a.hitsSince(days)
	hits, err := a.st.ListGuardrailHits(ctx, g.ID, since)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	out := make([]guardrailDayDTO, days)
	for i := range out {
		out[i].Date = since.AddDate(0, 0, i).Format(time.DateOnly)
	}
	for _, h := range hits {
		i := int(h.Hour.Sub(since) / (24 * time.Hour))
		if i < 0 || i >= days {
			continue
		}
		switch h.Verdict {
		case "blocked":
			out[i].Blocked += h.Requests
		case "redacted":
			out[i].Redacted += h.Requests
		case "failed":
			out[i].Failed += h.Requests
		default:
			out[i].Recorded += h.Requests
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
	return nil
}

type keyGuardrailDTO struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// Scope is the highest level the guardrail reaches the key from, and
	// Source the name of the org, policy or team there.
	Scope  string `json:"scope"`
	Source string `json:"source"`
}

// getKeyGuardrails lists the guardrails aimed at a key or at what it belongs
// to, without their rules.
func (a *api) getKeyGuardrails(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	list, err := orgGuardrails(ctx, a.st)
	if err != nil {
		return err
	}
	targets, err := a.st.ListGuardrailTargets(ctx)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	names, err := targetNames(ctx, a.st)
	if err != nil {
		return err
	}
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	levels := []targetKey{{store.GuardrailOrg, k.OrgID}, {store.GuardrailPolicy, deref(k.PolicyID)},
		{store.GuardrailTeam, deref(k.TeamID)}, {store.GuardrailKey, k.ID}}
	out := []keyGuardrailDTO{}
	for _, g := range list {
		for _, l := range levels {
			if l.id == "" || !slices.Contains(targets, store.GuardrailTarget{GuardrailID: g.ID, Scope: l.scope, ScopeID: l.id}) {
				continue
			}
			out = append(out, keyGuardrailDTO{ID: g.ID, Name: g.Name, Enabled: g.Enabled, Scope: string(l.scope), Source: names[l]})
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
	return nil
}
