package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"reflect"
	"slices"
	"strconv"

	"gopkg.in/yaml.v3"

	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// Declarative apply (GitOps). Apply never writes to the store itself: for each
// difference it calls the normal route's handler, so validation, guards, roles
// and audit events are the same as for a request made by hand. It never
// deletes.

type applyBundle struct {
	Org              *applyScope           `json:"org"`
	Teams            []applyTeam           `json:"teams"`
	Providers        []applyProvider       `json:"providers"`
	Configs          []applyConfig         `json:"configs"`
	ModelDeployments []applyDeployment     `json:"model_deployments"`
	Aliases          []applyAlias          `json:"aliases"`
	ServiceAccounts  []applyServiceAccount `json:"service_accounts"`
	SharedBudgets    []applySharedBudget   `json:"shared_budgets"`
}

type applyScope struct {
	Policy  map[string]json.RawMessage `json:"policy"`
	Budgets []budgetInput              `json:"budgets"`
}

type applyTeam struct {
	Slug string  `json:"slug"`
	Name *string `json:"name"`
	applyScope
}

type applyProvider struct {
	Slug        string            `json:"slug"`
	Type        string            `json:"type"`
	Name        *string           `json:"name"`
	BaseURL     *string           `json:"base_url"`
	Settings    json.RawMessage   `json:"settings"`
	Enabled     *bool             `json:"enabled"`
	Credentials []applyCredential `json:"credentials"`
	Models      []applyModel      `json:"models"`
}

type applyCredential struct {
	Label   string          `json:"label"`
	Secret  *secrets.Secret `json:"secret"`
	Weight  *int            `json:"weight"`
	Enabled *bool           `json:"enabled"`
}

type applyModel struct {
	Name            string          `json:"name"`
	UpstreamID      *string         `json:"upstream_id"`
	PricingOverride json.RawMessage `json:"pricing_override"`
	Capabilities    json.RawMessage `json:"capabilities"`
	Enabled         *bool           `json:"enabled"`
}

type applyConfig struct {
	Name string          `json:"name"`
	Body json.RawMessage `json:"body"`
}

type applyDeployment struct {
	Name        string            `json:"name"`
	Deployments []deploymentInput `json:"deployments"`
}

type applyAlias struct {
	Name string `json:"name"`
	// Config is the name of a routing config.
	Config string `json:"config"`
}

type applyServiceAccount struct {
	// Team is the owning team's slug.
	Team     string `json:"team"`
	Name     string `json:"name"`
	Disabled *bool  `json:"disabled"`
	applyScope
}

type applySharedBudget struct {
	Name string `json:"name"`
	// Provider is a provider slug; absent on create means every provider.
	Provider *string       `json:"provider"`
	Budgets  []budgetInput `json:"budgets"`
}

type applyChange struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Action string `json:"action"`
}

type applyResult struct {
	DryRun  bool          `json:"dry_run"`
	Changes []applyChange `json:"changes"`
}

const (
	applyCreate = "create"
	applyUpdate = "update"
)

var errDryRun = errors.New("dry run")

func (a *api) apply(w http.ResponseWriter, r *http.Request) error {
	dry := false
	if v := r.URL.Query().Get("dry_run"); v != "" {
		var err error
		if dry, err = strconv.ParseBool(v); err != nil {
			return badRequest("dry_run must be true or false")
		}
	}
	bundle, err := a.readBundle(w, r)
	if err != nil {
		return err
	}
	out := applyResult{DryRun: dry, Changes: []applyChange{}}
	err = a.st.InTx(r.Context(), func(tx store.Store) error {
		run := &applyRun{a: a.withStore(tx), r: r, ctx: r.Context()}
		if err := run.all(bundle); err != nil {
			return err
		}
		out.Changes = append(out.Changes, run.changes...)
		if dry {
			return errDryRun
		}
		return nil
	})
	if err != nil && !errors.Is(err, errDryRun) {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// readBundle reads a YAML or JSON bundle. Parse errors never quote the body,
// which may hold secrets.
func (a *api) readBundle(w http.ResponseWriter, r *http.Request) (applyBundle, error) {
	var b applyBundle
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !slices.Contains([]string{"application/yaml", "application/x-yaml", "text/yaml", "application/json"}, mt) {
		return b, apiError{Status: http.StatusUnsupportedMediaType, Code: codeUnsupportedMediaType,
			Message: "Content-Type must be application/yaml or application/json"}
	}
	dec := yaml.NewDecoder(http.MaxBytesReader(w, r.Body, a.maxBody))
	var doc any
	if err := dec.Decode(&doc); err != nil {
		var mbe *http.MaxBytesError
		switch {
		case errors.As(err, &mbe):
			return b, decodeError(err)
		case errors.Is(err, io.EOF):
			return b, badRequest("request body is empty")
		}
		return b, badRequest("bundle is not valid YAML")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return b, badRequest("bundle must be a single YAML document")
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return b, badRequest("bundle keys must be strings")
	}
	jd := json.NewDecoder(bytes.NewReader(raw))
	jd.DisallowUnknownFields()
	if err := jd.Decode(&b); err != nil {
		return b, decodeError(err)
	}
	return b, b.checkKeys()
}

// checkKeys refuses an entry without its natural key, or one listed twice:
// either would make a second apply do something else than the first.
func (b applyBundle) checkKeys() error {
	seen := map[string]bool{}
	var bad error
	add := func(at string, parts ...string) {
		if bad != nil {
			return
		}
		if parts[len(parts)-1] == "" {
			bad = badRequest(at + ": the identifying field (slug, name or label) is required")
			return
		}
		k := fmt.Sprintf("%q", parts)
		if seen[k] {
			bad = badRequest(at + ": listed twice")
		}
		seen[k] = true
	}
	for i, t := range b.Teams {
		add(fmt.Sprintf("teams[%d]", i), "team", t.Slug)
	}
	for i, p := range b.Providers {
		add(fmt.Sprintf("providers[%d]", i), "provider", p.Slug)
		for j, c := range p.Credentials {
			add(fmt.Sprintf("providers[%d].credentials[%d]", i, j), "credential", p.Slug, c.Label)
		}
		for j, m := range p.Models {
			add(fmt.Sprintf("providers[%d].models[%d]", i, j), "model", p.Slug, m.Name)
		}
	}
	for i, c := range b.Configs {
		add(fmt.Sprintf("configs[%d]", i), "config", c.Name)
	}
	for i, d := range b.ModelDeployments {
		add(fmt.Sprintf("model_deployments[%d]", i), "alias", d.Name)
	}
	for i, al := range b.Aliases {
		add(fmt.Sprintf("aliases[%d]", i), "alias", al.Name)
	}
	for i, s := range b.ServiceAccounts {
		add(fmt.Sprintf("service_accounts[%d]", i), "service_account", s.Team, s.Name)
	}
	for i, s := range b.SharedBudgets {
		add(fmt.Sprintf("shared_budgets[%d]", i), "shared_budget", s.Name)
	}
	return bad
}

// withStore is a copy of a bound to st, with what the config write handlers
// use.
func (a *api) withStore(st store.Store) *api {
	b := &api{st: st, cipher: a.cipher, reg: a.reg, guard: a.guard, upstream: a.upstream,
		sessions: a.sessions, log: a.log, maxBody: a.maxBody, now: a.now}
	b.auditPruned.Store(a.auditPruned.Load())
	return b
}

type applyRun struct {
	a       *api // bound to the transaction
	r       *http.Request
	ctx     context.Context
	changes []applyChange
}

// discardResponse captures what a handler writes.
type discardResponse struct {
	header http.Header
	body   bytes.Buffer
}

func (d *discardResponse) Header() http.Header         { return d.header }
func (d *discardResponse) Write(b []byte) (int, error) { return d.body.Write(b) }
func (d *discardResponse) WriteHeader(int)             {}

// call runs the route opID as the caller, with its role check and audit event,
// and records the change. It returns the id in the response, if any.
func (x *applyRun) call(kind, name, action, opID string, params map[string]string, body any) (string, error) {
	routes := x.a.routes()
	i := slices.IndexFunc(routes, func(rt route) bool { return rt.OperationID == opID })
	if i < 0 {
		return "", fmt.Errorf("apply: no route %q", opID)
	}
	rt := routes[i]
	if !rt.Access.allows(principalFrom(x.ctx).User.Role) {
		return "", forbidden("your role does not allow this operation")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", badRequest("bundle holds a value that is not valid JSON")
	}
	req := x.r.Clone(x.ctx)
	req.Method, req.URL.RawQuery = rt.Method, ""
	req.URL.Path, req.URL.RawPath = apiPrefix+rt.Path, ""
	req.Header = http.Header{"Content-Type": {"application/json"}}
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
	for k, v := range params {
		req.SetPathValue(k, v)
	}
	handle := rt.handle
	if op, ok := auditedOps[opID]; ok {
		handle = x.a.audited(op, pathParams(rt.Path), handle)
	}
	res := &discardResponse{header: http.Header{}}
	if err := handle(res, req); err != nil {
		return "", err
	}
	x.changes = append(x.changes, applyChange{Kind: kind, Name: name, Action: action})
	var out idRef
	_ = json.Unmarshal(res.body.Bytes(), &out) // a list or policy response has no id
	return out.ID, nil
}

// at prefixes an error with the bundle entry it came from.
func at(err error, format string, args ...any) error {
	if err == nil {
		return nil
	}
	e := asAPIError(err)
	e.Message = fmt.Sprintf(format, args...) + ": " + e.Message
	return e
}

// sameJSON compares two JSON documents by value. Empty means def.
func sameJSON(x, y json.RawMessage, def string) bool {
	var a, b any
	if json.Unmarshal(orRaw(x, def), &a) != nil || json.Unmarshal(orRaw(y, def), &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// set adds a field to a patch when the bundle declares a different value.
func set[T comparable](patch map[string]any, field string, want *T, have T) {
	if want != nil && *want != have {
		patch[field] = *want
	}
}

func (x *applyRun) orgID() string { return principalFrom(x.ctx).User.OrgID }

// all applies the bundle, referenced resources first.
func (x *applyRun) all(b applyBundle) error {
	teams := map[string]string{} // slug to id
	list, err := x.a.st.ListTeams(x.ctx, x.orgID())
	if err != nil {
		return mapStoreError(opRead, err)
	}
	have := map[string]store.Team{}
	for _, t := range list {
		teams[t.Slug], have[t.Slug] = t.ID, t
	}
	for i, t := range b.Teams {
		cur, ok := have[t.Slug]
		if !ok {
			body := map[string]any{"slug": t.Slug}
			if t.Name != nil {
				body["name"] = *t.Name
			}
			if cur.ID, err = x.call("team", t.Slug, applyCreate, "createTeam", nil, body); err != nil {
				return at(err, "teams[%d]", i)
			}
			teams[t.Slug] = cur.ID
		} else {
			patch := map[string]any{}
			set(patch, "name", t.Name, cur.Name)
			if len(patch) > 0 {
				if _, err := x.call("team", t.Slug, applyUpdate, "updateTeam", map[string]string{"id": cur.ID}, patch); err != nil {
					return at(err, "teams[%d]", i)
				}
			}
		}
		if err := x.scope("team", t.Slug, store.ScopeTeam, cur.ID, "putTeamPolicy", "putTeamBudget", t.applyScope); err != nil {
			return at(err, "teams[%d]", i)
		}
	}
	for i, p := range b.Providers {
		if err := x.provider(p); err != nil {
			return at(err, "providers[%d]", i)
		}
	}
	for i, c := range b.Configs {
		if err := x.config(c); err != nil {
			return at(err, "configs[%d]", i)
		}
	}
	for i, d := range b.ModelDeployments {
		if err := x.deployment(d); err != nil {
			return at(err, "model_deployments[%d]", i)
		}
	}
	for i, al := range b.Aliases {
		if err := x.alias(al); err != nil {
			return at(err, "aliases[%d]", i)
		}
	}
	for i, s := range b.ServiceAccounts {
		teamID, ok := teams[s.Team]
		if !ok {
			return at(invalidReference("team does not name an existing team"), "service_accounts[%d]", i)
		}
		if err := x.serviceAccount(s, teamID); err != nil {
			return at(err, "service_accounts[%d]", i)
		}
	}
	for i, s := range b.SharedBudgets {
		if err := x.sharedBudget(s); err != nil {
			return at(err, "shared_budgets[%d]", i)
		}
	}
	if b.Org != nil {
		if err := x.scope("org", "org", store.ScopeOrg, x.orgID(), "putOrgPolicy", "putOrgBudget", *b.Org); err != nil {
			return at(err, "org")
		}
	}
	return nil
}

// scope sets the policy and budgets declared for an org, team or service
// account.
func (x *applyRun) scope(kind, name string, scope store.ScopeType, id, policyOp, budgetOp string, in applyScope) error {
	if in.Policy != nil {
		if len(in.Policy) == 0 {
			return badRequest("policy must not be empty: apply never removes a policy")
		}
		want, err := json.Marshal(in.Policy)
		if err != nil {
			return badRequest("policy is not valid JSON")
		}
		cur, err := x.a.st.GetPolicy(x.ctx, scope, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return mapStoreError(opRead, err)
		}
		if err != nil || !sameJSON(cur.Body, want, "{}") {
			action := applyUpdate
			if err != nil {
				action = applyCreate
			}
			if _, err := x.call(kind+"_policy", name, action, policyOp, map[string]string{"id": id}, in.Policy); err != nil {
				return err
			}
		}
	}
	return x.budgets(kind, name, scope, id, budgetOp, in.Budgets)
}

// budgets puts each declared period whose limit differs. Other periods stay.
func (x *applyRun) budgets(kind, name string, scope store.ScopeType, id, opID string, in []budgetInput) error {
	want, err := budgetRows(scope, in)
	if err != nil {
		return err
	}
	for _, w := range want {
		cur, err := x.a.st.GetBudget(x.ctx, scope, id, w.Period)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return mapStoreError(opRead, err)
		}
		action := applyCreate
		if err == nil {
			if cur.LimitNanoUSD == w.LimitNanoUSD {
				continue
			}
			action = applyUpdate
		}
		body := budgetPutRequest{LimitUSD: new(float64(w.LimitNanoUSD) / nanoPerUSD)}
		params := map[string]string{"id": id, "period": string(w.Period)}
		if _, err := x.call(kind+"_budget", name+"/"+string(w.Period), action, opID, params, body); err != nil {
			return err
		}
	}
	return nil
}

func (x *applyRun) providerBySlug(slug string) (store.Provider, bool, error) {
	p, err := x.a.st.GetProviderBySlug(x.ctx, x.orgID(), slug)
	if errors.Is(err, store.ErrNotFound) {
		return store.Provider{}, false, nil
	}
	if err != nil {
		return store.Provider{}, false, mapStoreError(opRead, err)
	}
	return p, true, nil
}

func (x *applyRun) provider(p applyProvider) error {
	cur, ok, err := x.providerBySlug(p.Slug)
	if err != nil {
		return err
	}
	var creds []store.ProviderCredential
	if ok {
		if creds, err = x.a.st.ListCredentials(x.ctx, cur.ID); err != nil {
			return mapStoreError(opRead, err)
		}
	}
	if !ok {
		body := map[string]any{"slug": p.Slug, "type": p.Type, "enabled": p.Enabled}
		if p.Settings != nil {
			body["settings"] = p.Settings
		}
		if p.Name != nil {
			body["name"] = *p.Name
		}
		if p.BaseURL != nil {
			body["base_url"] = *p.BaseURL
		}
		if cur.ID, err = x.call("provider", p.Slug, applyCreate, "createProvider", nil, body); err != nil {
			return err
		}
	} else {
		if p.Type != "" && p.Type != cur.Type {
			return badRequest("slug and type are immutable")
		}
		patch := map[string]any{}
		next := cur
		set(patch, "name", p.Name, cur.Name)
		set(patch, "base_url", p.BaseURL, cur.BaseURL)
		set(patch, "enabled", p.Enabled, cur.Enabled)
		if p.BaseURL != nil {
			next.BaseURL = *p.BaseURL
		}
		if p.Settings != nil && !sameJSON(p.Settings, cur.Settings, "{}") {
			patch["settings"], next.Settings = p.Settings, p.Settings
		}
		if len(patch) > 0 {
			// A move needs every stored secret typed in again; the route
			// refuses the change if the bundle does not carry them all.
			if x.a.destination(cur) != x.a.destination(next) {
				var again []map[string]string
				for _, s := range creds {
					for _, c := range p.Credentials {
						if c.Label == s.Label && c.Secret != nil {
							again = append(again, map[string]string{"id": s.ID, "secret": c.Secret.Reveal()})
						}
					}
				}
				patch["credentials"] = again
			}
			if _, err := x.call("provider", p.Slug, applyUpdate, "updateProvider", map[string]string{"id": cur.ID}, patch); err != nil {
				return err
			}
			if creds, err = x.a.st.ListCredentials(x.ctx, cur.ID); err != nil {
				return mapStoreError(opRead, err)
			}
		}
	}
	for i, c := range p.Credentials {
		if err := x.credential(p.Slug, cur.ID, c, creds); err != nil {
			return at(err, "credentials[%d]", i)
		}
	}
	return x.models(p.Slug, cur.ID, p.Models)
}

func (x *applyRun) credential(slug, providerID string, c applyCredential, stored []store.ProviderCredential) error {
	var found []store.ProviderCredential
	for _, s := range stored {
		if s.Label == c.Label {
			found = append(found, s)
		}
	}
	name := slug + "/" + c.Label
	body := map[string]any{}
	switch len(found) {
	case 0:
		body["label"], body["weight"], body["enabled"] = c.Label, c.Weight, c.Enabled
		if c.Secret != nil {
			body["secret"] = c.Secret.Reveal()
		}
		_, err := x.call("credential", name, applyCreate, "createCredential", map[string]string{"id": providerID}, body)
		return err
	case 1:
		cur := found[0]
		set(body, "weight", c.Weight, cur.Weight)
		set(body, "enabled", c.Enabled, cur.Enabled)
		if c.Secret != nil && !x.sameSecret(cur, *c.Secret) {
			body["secret"] = c.Secret.Reveal()
		}
		if len(body) == 0 {
			return nil
		}
		params := map[string]string{"id": providerID, "cred_id": cur.ID}
		_, err := x.call("credential", name, applyUpdate, "updateCredential", params, body)
		return err
	}
	return badRequest("several stored credentials have this label: give them distinct labels first")
}

// sameSecret reports whether c already holds want. A secret that cannot be
// decrypted is treated as different, so it is written again.
func (x *applyRun) sameSecret(c store.ProviderCredential, want secrets.Secret) bool {
	if x.a.cipher == nil {
		return false
	}
	have, err := x.a.cipher.Decrypt(c.Ciphertext, secrets.CredentialAAD(c.ID))
	return err == nil && have.Reveal() == want.Reveal()
}

func (x *applyRun) models(slug, providerID string, in []applyModel) error {
	if len(in) == 0 {
		return nil
	}
	list, err := x.a.st.ListModels(x.ctx, providerID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	for i, m := range in {
		name := slug + "/" + m.Name
		j := slices.IndexFunc(list, func(s store.Model) bool { return s.Name == m.Name })
		body := map[string]any{}
		if j < 0 {
			body["provider_id"], body["name"], body["enabled"] = providerID, m.Name, m.Enabled
			if m.UpstreamID != nil {
				body["upstream_id"] = *m.UpstreamID
			}
			if m.PricingOverride != nil {
				body["pricing_override"] = m.PricingOverride
			}
			if m.Capabilities != nil {
				body["capabilities"] = m.Capabilities
			}
			if _, err := x.call("model", name, applyCreate, "createModel", nil, body); err != nil {
				return at(err, "models[%d]", i)
			}
			continue
		}
		cur := list[j]
		set(body, "upstream_id", m.UpstreamID, cur.UpstreamID)
		set(body, "enabled", m.Enabled, cur.Enabled)
		if m.PricingOverride != nil && !sameJSON(m.PricingOverride, cur.PricingOverride, "{}") {
			body["pricing_override"] = m.PricingOverride
		}
		if m.Capabilities != nil && !sameJSON(m.Capabilities, cur.Capabilities, "[]") {
			body["capabilities"] = m.Capabilities
		}
		if len(body) == 0 {
			continue
		}
		if _, err := x.call("model", name, applyUpdate, "updateModel", map[string]string{"id": cur.ID}, body); err != nil {
			return at(err, "models[%d]", i)
		}
	}
	return nil
}

func (x *applyRun) configByName(name string) (store.Config, bool, error) {
	list, err := x.a.st.ListConfigs(x.ctx, x.orgID())
	if err != nil {
		return store.Config{}, false, mapStoreError(opRead, err)
	}
	i := slices.IndexFunc(list, func(c store.Config) bool { return c.Name == name })
	if i < 0 {
		return store.Config{}, false, nil
	}
	return list[i], true, nil
}

func (x *applyRun) config(c applyConfig) error {
	cur, ok, err := x.configByName(c.Name)
	if err != nil {
		return err
	}
	if !ok {
		_, err = x.call("config", c.Name, applyCreate, "createConfig", nil, c)
		return err
	}
	if c.Body == nil || sameJSON(c.Body, cur.Body, "{}") {
		return nil
	}
	_, err = x.call("config", c.Name, applyUpdate, "updateConfig", map[string]string{"id": cur.ID},
		map[string]any{"body": c.Body})
	return err
}

func (x *applyRun) aliasByName(name string) (store.Alias, bool, error) {
	list, err := x.a.st.ListAliases(x.ctx, x.orgID())
	if err != nil {
		return store.Alias{}, false, mapStoreError(opRead, err)
	}
	i := slices.IndexFunc(list, func(al store.Alias) bool { return al.Name == name })
	if i < 0 {
		return store.Alias{}, false, nil
	}
	return list[i], true, nil
}

func (x *applyRun) deployment(d applyDeployment) error {
	al, ok, err := x.aliasByName(d.Name)
	if err != nil {
		return err
	}
	if !ok {
		_, err = x.call("model_deployment", d.Name, applyCreate, "createModelDeployment", nil,
			map[string]any{"name": d.Name, "deployments": d.Deployments})
		return err
	}
	c, err := x.a.st.GetConfig(x.ctx, al.ConfigID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	have, isModel := router.Deployments(c.Body)
	if !isModel {
		return apiError{Status: http.StatusConflict, Code: codeConflict, Message: "an alias with this name is not a model deployment"}
	}
	same := slices.EqualFunc(d.Deployments, have, func(w deploymentInput, h router.Deployment) bool {
		weight := 1.0
		if w.Weight != nil {
			weight = *w.Weight
		}
		return w.Model == h.Model && weight == h.Weight
	})
	if d.Deployments == nil || same {
		return nil
	}
	_, err = x.call("model_deployment", d.Name, applyUpdate, "updateModelDeployment", map[string]string{"id": al.ID},
		map[string]any{"deployments": d.Deployments})
	return err
}

func (x *applyRun) alias(in applyAlias) error {
	al, ok, err := x.aliasByName(in.Name)
	if err != nil {
		return err
	}
	c, found, err := x.configByName(in.Config)
	if err != nil {
		return err
	}
	if !found {
		return invalidReference("config does not name an existing config")
	}
	if !ok {
		_, err = x.call("alias", in.Name, applyCreate, "createAlias", nil, aliasCreateRequest{Name: in.Name, ConfigID: c.ID})
		return err
	}
	if al.ConfigID == c.ID {
		return nil
	}
	_, err = x.call("alias", in.Name, applyUpdate, "updateAlias", map[string]string{"id": al.ID},
		map[string]any{"config_id": c.ID})
	return err
}

func (x *applyRun) serviceAccount(s applyServiceAccount, teamID string) error {
	list, err := x.a.st.ListServiceAccounts(x.ctx, x.orgID())
	if err != nil {
		return mapStoreError(opRead, err)
	}
	var found []store.ServiceAccount
	for _, sa := range list {
		if sa.TeamID == teamID && sa.Name == s.Name {
			found = append(found, sa)
		}
	}
	name := s.Team + "/" + s.Name
	var cur store.ServiceAccount
	switch len(found) {
	case 0:
		cur.ID, err = x.call("service_account", name, applyCreate, "createServiceAccount", nil,
			serviceAccountCreateRequest{TeamID: teamID, Name: s.Name})
		if err != nil {
			return err
		}
	case 1:
		cur = found[0]
	default:
		return badRequest("several service accounts of this team have this name")
	}
	if s.Disabled != nil && *s.Disabled != cur.Disabled {
		if _, err := x.call("service_account", name, applyUpdate, "updateServiceAccount",
			map[string]string{"id": cur.ID}, map[string]any{"disabled": *s.Disabled}); err != nil {
			return err
		}
	}
	return x.scope("service_account", name, store.ScopeServiceAccount, cur.ID,
		"putServiceAccountPolicy", "putServiceAccountBudget", s.applyScope)
}

func (x *applyRun) sharedBudget(s applySharedBudget) error {
	list, err := x.a.st.ListSharedBudgets(x.ctx, x.orgID())
	if err != nil {
		return mapStoreError(opRead, err)
	}
	var providerID *string
	if s.Provider != nil {
		p, ok, err := x.providerBySlug(*s.Provider)
		if err != nil {
			return err
		}
		if !ok {
			return invalidReference("provider does not name an existing provider")
		}
		providerID = &p.ID
	}
	i := slices.IndexFunc(list, func(b store.SharedBudget) bool { return b.Name == s.Name })
	if i < 0 {
		_, err = x.call("shared_budget", s.Name, applyCreate, "createSharedBudget", nil,
			sharedBudgetCreate{Name: s.Name, ProviderID: providerID, Budgets: s.Budgets})
		return err
	}
	cur := list[i]
	if providerID != nil && (cur.ProviderID == nil || *cur.ProviderID != *providerID) {
		return badRequest("the provider of a shared budget cannot be changed")
	}
	return x.budgets("shared_budget", s.Name, store.ScopeShared, cur.ID, "putSharedBudgetPeriod", s.Budgets)
}
