package admin

// Guardrails that ask somebody outside the gateway (WI-79): an admin's web
// service or an AI judge. Their secrets are sealed, never returned, and bound
// to the kind and destination they were entered for. Neither settings nor tried
// text is ever logged or audited.

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

type guardrailKindDTO struct {
	ID      string             `json:"id"`
	Name    string             `json:"name"`
	Does    string             `json:"does"`
	Misses  string             `json:"misses"`
	Docs    string             `json:"docs"`
	CanHide bool               `json:"can_hide"`
	Outside bool               `json:"outside"`
	Fields  []guardcheck.Field `json:"fields"`
}

func (a *api) listGuardrailKinds(w http.ResponseWriter, _ *http.Request) error {
	out := []guardrailKindDTO{}
	for _, k := range guardcheck.Kinds() {
		out = append(out, guardrailKindDTO{ID: k.ID, Name: k.Name, Does: k.Does, Misses: k.Misses, Docs: k.Docs,
			CanHide: k.CanHide, Outside: k.Outside, Fields: k.Fields})
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
	return nil
}

func parseCheck(raw json.RawMessage) (guardcheck.Check, error) {
	c, err := guardcheck.ParseCheck(raw)
	if err != nil {
		return c, badRequest(err.Error())
	}
	if c.Settings == nil {
		c.Settings = map[string]string{}
	}
	return c, nil
}

// storedSecrets opens the secrets of a stored check; ok is false when they
// cannot be read.
func (a *api) storedSecrets(g store.Guardrail) (old guardcheck.Check, out map[string]string, ok bool) {
	old, err := guardcheck.ParseCheck(g.Check)
	if g.Secret == "" {
		return old, nil, true
	}
	if err != nil || a.cipher == nil {
		return old, nil, false
	}
	out, ok = snapshot.OpenGuardrailSecrets(a.cipher, g.ID, old, g.Secret)
	return old, out, ok
}

// checkSecrets is the secrets c is saved or tried with: those stored on g, with
// those sent on top ("" removes one). Stored secrets are never sent to a new
// kind or destination: changing either needs them again.
func (a *api) checkSecrets(g store.Guardrail, c guardcheck.Check, sent map[string]secrets.Secret) (map[string]string, error) {
	out := map[string]string{}
	if g.Secret != "" {
		old, stored, ok := a.storedSecrets(g)
		switch {
		case !ok && len(sent) == 0:
			return nil, badRequest("the stored secrets cannot be read; enter them again")
		case !ok:
		case old.Kind == c.Kind && slices.Equal(old.Destinations(), c.Destinations()):
			maps.Copy(out, stored)
		default:
			for name := range stored {
				if _, again := sent[name]; !again {
					return nil, badRequest("enter the secrets again to change where the text is sent")
				}
			}
		}
	}
	for name, v := range sent {
		if out[name] = v.Reveal(); out[name] == "" {
			delete(out, name)
		}
	}
	return out, nil
}

// orgHasModel reports whether name is an alias or a provider/model of the org.
func orgHasModel(ctx context.Context, st store.Store, orgID, name string) (bool, error) {
	aliases, err := st.ListAliases(ctx, orgID)
	if err != nil {
		return false, mapStoreError(opRead, err)
	}
	if slices.ContainsFunc(aliases, func(a store.Alias) bool { return a.Name == name }) {
		return true, nil
	}
	slug, model, ok := strings.Cut(name, "/")
	if !ok {
		return false, nil
	}
	p, err := st.GetProviderBySlug(ctx, orgID, slug)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, mapStoreError(opRead, err)
	}
	models, err := st.ListModels(ctx, p.ID)
	if err != nil {
		return false, mapStoreError(opRead, err)
	}
	return slices.ContainsFunc(models, func(m store.Model) bool { return m.Name == model }), nil
}

// validCheck checks a check as it would run: its fields, its address and, for
// the keys and models it names, that the org has them.
func (a *api) validCheck(ctx context.Context, st store.Store, c guardcheck.Check, sec map[string]string) error {
	if err := c.Validate(sec); err != nil {
		return badRequest(err.Error())
	}
	if _, err := a.checks.New(c, sec); err != nil {
		return badRequest(err.Error())
	}
	kind, _ := guardcheck.Lookup(c.Kind)
	orgID := principalFrom(ctx).User.OrgID
	for _, f := range kind.Fields {
		v := c.Settings[f.Name]
		if v == "" {
			continue
		}
		switch f.Type {
		case guardcheck.FieldKey:
			k, err := st.GetVirtualKey(ctx, v)
			if errors.Is(err, store.ErrNotFound) || err == nil && k.OrgID != orgID {
				return invalidReference(f.Name + " does not refer to a key of this organisation")
			}
			if err != nil {
				return mapStoreError(opRead, err)
			}
		case guardcheck.FieldModel:
			ok, err := orgHasModel(ctx, st, orgID, v)
			if err != nil {
				return err
			}
			if !ok {
				return invalidReference(f.Name + " does not refer to a model or alias of this organisation")
			}
		}
	}
	return nil
}

// setCheck writes a check and its secrets onto g. raw nil keeps the stored
// check.
func (a *api) setCheck(ctx context.Context, st store.Store, g *store.Guardrail, raw json.RawMessage, sent map[string]secrets.Secret) error {
	if raw == nil {
		raw = g.Check
	}
	c, err := parseCheck(raw)
	if err != nil {
		return err
	}
	sec, err := a.checkSecrets(*g, c, sent)
	if err != nil {
		return err
	}
	if err := a.validCheck(ctx, st, c, sec); err != nil {
		return err
	}
	sealed := ""
	if len(sec) > 0 {
		if a.cipher == nil {
			return errNoMasterKey()
		}
		plain, err := json.Marshal(sec)
		if err != nil {
			return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
		}
		if sealed, err = a.cipher.Seal(plain, snapshot.GuardrailSecretLabel(g.ID, c)); err != nil {
			return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
		}
	}
	stored, err := json.Marshal(c)
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	g.Check, g.Secret, g.Rules = stored, sealed, json.RawMessage(`[]`)
	return nil
}

// tryTimeout bounds a tried check, under the listener's own write deadline.
const tryTimeout = guardcheck.MaxTimeoutMS*time.Millisecond + 10*time.Second

// tryCheck runs one check over sample text as live traffic would: it calls the
// real service, or asks the real model. Nothing is stored.
func (a *api) tryCheck(w http.ResponseWriter, r *http.Request, raw json.RawMessage, sent map[string]secrets.Secret,
	guardrailID, direction, text string) error {
	ctx := r.Context()
	c, err := parseCheck(raw)
	if err != nil {
		return err
	}
	var g store.Guardrail
	name := "try"
	if guardrailID != "" {
		if g, err = orgGuardrail(ctx, a.st, guardrailID); err != nil {
			return err
		}
		if g.Check == nil {
			return badRequest("guardrail_id does not refer to a guardrail with a check")
		}
		name = g.Name
	}
	sec, err := a.checkSecrets(g, c, sent)
	if err != nil {
		return err
	}
	if err := a.validCheck(ctx, a.st, c, sec); err != nil {
		return err
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(tryTimeout))
	dir := guardcheck.DirRequest
	if direction == "output" {
		dir = guardcheck.DirReply
	}
	var texts []string
	if strings.TrimSpace(text) != "" {
		texts = []string{text}
	}
	res := a.checks.Run(ctx, []guardcheck.Spec{{ID: "try", Name: name, Check: c, Secrets: sec}}, dir, texts, false)
	out := guardrailTryDTO{Verdict: "allowed", Matches: []guardrailMatchDTO{}}
	for _, o := range res.Outcomes {
		switch o.Verdict {
		case guardcheck.VerdictBlocked:
			out.Verdict = "blocked"
		case guardcheck.VerdictRedacted:
			out.Verdict = "hidden"
			if len(res.Texts) == 1 {
				out.Text = res.Texts[0]
			}
		case guardcheck.VerdictAudit:
			out.Verdict = "recorded"
		case guardcheck.VerdictFailed:
			out.Verdict, out.Reason = "failed", string(o.Reason)
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
