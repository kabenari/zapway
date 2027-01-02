package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/store"
)

const (
	auditRetention   = 90 * 24 * time.Hour
	auditPruneEvery  = 24 * time.Hour
	auditWriteWait   = 5 * time.Second
	maxAuditDetail   = 16 << 10
	maxAuditString   = 200
	maxAuditResponse = 2 << 20

	actorUser      = "user"
	actorAnonymous = "anonymous"
	actorSystem    = "system"
)

// auditOp says how one route appears in the audit log.
type auditOp struct {
	action   string
	resource string
	// idParam is the path value naming the resource; "" means the id of the
	// response (a create), or for the org scope the caller's org.
	idParam string
	// noBody keeps the request body out of the event altogether.
	noBody bool
	// failures also records a refused password.
	failures bool
}

// auditedOps lists every route that changes something, by operation id.
var auditedOps = map[string]auditOp{
	"login":          {action: "user.login", resource: "user", noBody: true, failures: true},
	"logout":         {action: "user.logout", resource: "user", noBody: true},
	"changePassword": {action: "user.password_change", resource: "user", noBody: true, failures: true},

	"confirmPasswordReset": {action: "user.password_reset", resource: "user", noBody: true},
	"startTwoStep":         {action: "user.two_step_setup", resource: "user", noBody: true, failures: true},
	"confirmTwoStep":       {action: "user.two_step_on", resource: "user", noBody: true},
	"replaceRecoveryCodes": {action: "user.recovery_codes_replace", resource: "user", noBody: true, failures: true},
	"disableTwoStep":       {action: "user.two_step_off", resource: "user", noBody: true, failures: true},
	"resetUserTwoStep":     {action: "user.two_step_reset", resource: "user", idParam: "id"},
	"putSignInSettings":    {action: "security.sign_in_set", resource: "org"},
	"putKeyAllowedSources": {action: "key.allowed_sources_set", resource: "key", idParam: "id"},

	"runSelfTest":   {action: "security.self_test_run", resource: "org"},
	"runPromptTest": {action: "security.prompt_test_run", resource: "org"},

	"putProtection":    {action: "security.auto_protect_set", resource: "org"},
	"putKeyProtection": {action: "key.auto_protect_set", resource: "key", idParam: "id"},
	"resumeKey":        {action: "key.resumed", resource: "key", idParam: "id"},
	"stopTraffic":      {action: "traffic.stopped", resource: "org"},
	"startTraffic":     {action: "traffic.started", resource: "org"},

	"createUser": {action: "user.create", resource: "user"},
	"updateUser": {action: "user.update", resource: "user", idParam: "id"},
	"deleteUser": {action: "user.delete", resource: "user", idParam: "id"},

	"createTeam":       {action: "team.create", resource: "team"},
	"updateTeam":       {action: "team.update", resource: "team", idParam: "id"},
	"deleteTeam":       {action: "team.delete", resource: "team", idParam: "id"},
	"addTeamMember":    {action: "team.member_add", resource: "team", idParam: "id"},
	"removeTeamMember": {action: "team.member_remove", resource: "team", idParam: "id"},

	"putOrgPolicy":            {action: "policy.set", resource: "org"},
	"putTeamPolicy":           {action: "policy.set", resource: "team", idParam: "id"},
	"putServiceAccountPolicy": {action: "policy.set", resource: "service_account", idParam: "id"},
	"putKeyPolicy":            {action: "policy.set", resource: "key", idParam: "id"},
	"putKeyLimits":            {action: "key.limits_set", resource: "key", idParam: "id"},

	"putOrgBudget":               {action: "budget.set", resource: "org"},
	"deleteOrgBudget":            {action: "budget.delete", resource: "org"},
	"putTeamBudget":              {action: "budget.set", resource: "team", idParam: "id"},
	"deleteTeamBudget":           {action: "budget.delete", resource: "team", idParam: "id"},
	"putServiceAccountBudget":    {action: "budget.set", resource: "service_account", idParam: "id"},
	"deleteServiceAccountBudget": {action: "budget.delete", resource: "service_account", idParam: "id"},
	"putKeyBudget":               {action: "budget.set", resource: "key", idParam: "id"},
	"deleteKeyBudget":            {action: "budget.delete", resource: "key", idParam: "id"},
	"createSharedBudget":         {action: "shared_budget.create", resource: "shared_budget"},
	"updateSharedBudget":         {action: "shared_budget.update", resource: "shared_budget", idParam: "id"},
	"deleteSharedBudget":         {action: "shared_budget.delete", resource: "shared_budget", idParam: "id"},
	"putSharedBudgetPeriod":      {action: "budget.set", resource: "shared_budget", idParam: "id"},
	"deleteSharedBudgetPeriod":   {action: "budget.delete", resource: "shared_budget", idParam: "id"},

	"createServiceAccount": {action: "service_account.create", resource: "service_account"},
	"updateServiceAccount": {action: "service_account.update", resource: "service_account", idParam: "id"},
	"deleteServiceAccount": {action: "service_account.delete", resource: "service_account", idParam: "id"},

	"createProvider":           {action: "provider.create", resource: "provider"},
	"updateProvider":           {action: "provider.update", resource: "provider", idParam: "id"},
	"deleteProvider":           {action: "provider.delete", resource: "provider", idParam: "id"},
	"createCredential":         {action: "credential.create", resource: "credential"},
	"updateCredential":         {action: "credential.update", resource: "credential", idParam: "cred_id"},
	"putProviderLimits":        {action: "provider.limits", resource: "provider", idParam: "id"},
	"putCredentialLimits":      {action: "credential.limits", resource: "credential", idParam: "cred_id"},
	"putProviderCommitment":    {action: "provider.commitment_set", resource: "provider", idParam: "id"},
	"deleteProviderCommitment": {action: "provider.commitment_delete", resource: "provider", idParam: "id"},
	"deleteCredential":         {action: "credential.delete", resource: "credential", idParam: "cred_id"},

	"createModel":  {action: "model.create", resource: "model"},
	"updateModel":  {action: "model.update", resource: "model", idParam: "id"},
	"deleteModel":  {action: "model.delete", resource: "model", idParam: "id"},
	"importModels": {action: "model.import", resource: "provider", idParam: "id"},

	"createKey": {action: "key.create", resource: "key"},
	"updateKey": {action: "key.update", resource: "key", idParam: "id"},
	"deleteKey": {action: "key.delete", resource: "key", idParam: "id"},

	"createConfig": {action: "config.create", resource: "config"},
	"updateConfig": {action: "config.update", resource: "config", idParam: "id"},
	"deleteConfig": {action: "config.delete", resource: "config", idParam: "id"},

	"putAdvisories":         {action: "security.advisories_set", resource: "org"},
	"putModelFeed":          {action: "model_watch.feed_set", resource: "org"},
	"updateSecurityFinding": {action: "security_finding.update", resource: "security_finding", idParam: "id"},

	"createSkill":         {action: "skill.create", resource: "skill"},
	"importSkill":         {action: "skill.import", resource: "skill"},
	"createSkillVersion":  {action: "skill.edit", resource: "skill", idParam: "id"},
	"submitSkillVersion":  {action: "skill.submit", resource: "skill", idParam: "id"},
	"approveSkillVersion": {action: "skill.approve", resource: "skill", idParam: "id"},
	"rejectSkillVersion":  {action: "skill.reject", resource: "skill", idParam: "id"},
	"deleteSkill":         {action: "skill.delete", resource: "skill", idParam: "id"},

	"createTool":  {action: "tool.propose", resource: "tool"},
	"updateTool":  {action: "tool.edit", resource: "tool", idParam: "id"},
	"deleteTool":  {action: "tool.delete", resource: "tool", idParam: "id"},
	"approveTool": {action: "tool.approve", resource: "tool", idParam: "id"},
	"rejectTool":  {action: "tool.reject", resource: "tool", idParam: "id"},

	// A run's input is prompt text: never part of an event.
	"createSkillRun": {action: "skill_run.start", resource: "skill_run", noBody: true},
	"cancelSkillRun": {action: "skill_run.cancel", resource: "skill_run", idParam: "id"},
	"deleteSkillRun": {action: "skill_run.delete", resource: "skill_run", idParam: "id"},

	"addDefaultSkill": {action: "skill.add_default", resource: "skill"},

	// A trigger's input is prompt text too.
	"createSkillTrigger":  {action: "skill_trigger.create", resource: "skill_trigger", noBody: true},
	"deleteSkillTrigger":  {action: "skill_trigger.delete", resource: "skill_trigger", idParam: "trigger_id"},
	"putKeySkillsAllowed": {action: "key.skills_allowed", resource: "virtual_key", idParam: "id"},

	"createAlertChannel":       {action: "alert_channel.create", resource: "alert_channel"},
	"updateAlertChannel":       {action: "alert_channel.update", resource: "alert_channel", idParam: "id"},
	"deleteAlertChannel":       {action: "alert_channel.delete", resource: "alert_channel", idParam: "id"},
	"testAlertChannel":         {action: "alert_channel.test", resource: "alert_channel", idParam: "id"},
	"rotateAlertSigningSecret": {action: "alert_channel.rotate_secret", resource: "alert_channel", idParam: "id"},
	"putSettings":              {action: "settings.update", resource: "org"},

	// Dataset bodies are prompt text: never part of an event.
	"createDataset":        {action: "dataset.create", resource: "dataset", noBody: true},
	"createDatasetVersion": {action: "dataset.edit", resource: "dataset", idParam: "id", noBody: true},
	"deleteDataset":        {action: "dataset.delete", resource: "dataset", idParam: "id"},
	"createBenchmark":      {action: "benchmark.start", resource: "benchmark", noBody: true},
	"cancelBenchmark":      {action: "benchmark.cancel", resource: "benchmark", idParam: "id"},
	"deleteBenchmark":      {action: "benchmark.delete", resource: "benchmark", idParam: "id"},

	"createMCPServer":  {action: "mcp_server.create", resource: "mcp_server"},
	"updateMCPServer":  {action: "mcp_server.update", resource: "mcp_server", idParam: "id"},
	"deleteMCPServer":  {action: "mcp_server.delete", resource: "mcp_server", idParam: "id"},
	"putKeyMCPServers": {action: "key.mcp_servers_set", resource: "key", idParam: "id"},

	// Sample text and rules are never part of an event.
	"createGuardrail": {action: "guardrail.create", resource: "guardrail"},
	"updateGuardrail": {action: "guardrail.update", resource: "guardrail", idParam: "id"},
	"deleteGuardrail": {action: "guardrail.delete", resource: "guardrail", idParam: "id"},
	"tryGuardrail":    {action: "guardrail.try", resource: "org", noBody: true},

	"createAlias": {action: "alias.create", resource: "alias"},
	"updateAlias": {action: "alias.update", resource: "alias", idParam: "id"},
	"deleteAlias": {action: "alias.delete", resource: "alias", idParam: "id"},

	"createLimitPolicy":    {action: "limit_policy.create", resource: "limit_policy"},
	"updateLimitPolicy":    {action: "limit_policy.update", resource: "limit_policy", idParam: "id"},
	"deleteLimitPolicy":    {action: "limit_policy.delete", resource: "limit_policy", idParam: "id"},
	"createPolicyRequest":  {action: "policy_request.create", resource: "key", idParam: "id"},
	"approvePolicyRequest": {action: "policy_request.approve", resource: "key", idParam: "id"},
	"rejectPolicyRequest":  {action: "policy_request.reject", resource: "key", idParam: "id"},
	"putRequestTypes":      {action: "request_types.settings_set", resource: "org"},
	// Both take request text: never part of an event.
	"tryRequestType":           {action: "request_types.try", resource: "org", noBody: true},
	"checkRequestTypeAccuracy": {action: "request_types.accuracy", resource: "org", noBody: true},

	"createModelDeployment": {action: "model_deployment.create", resource: "model_deployment"},
	"updateModelDeployment": {action: "model_deployment.update", resource: "model_deployment", idParam: "id"},
	"deleteModelDeployment": {action: "model_deployment.delete", resource: "model_deployment", idParam: "id"},
}

// auditExempt lists the non-GET routes that change nothing.
var auditExempt = map[string]bool{
	// The e-mail it sends, if any, is recorded when it is sent.
	"requestPasswordReset": true,
	"runPlayground":        true, // spends; its cost is in usage
	"testConnection":       true,
	"testModel":            true,
	// Spends like runPlayground.
	"runPlaygroundEmbedding": true,
	"apply":                  true, // records one event per change, through the routes it calls
	// The playground's tool calls and tool chat, like runPlayground.
	"callPlaygroundTool":    true,
	"testSkillVersion":      true, // spends; its cost is in usage
	"runPlaygroundToolChat": true,
	"estimateBenchmark":     true, // reads
}

// auditSafeFields are the request fields whose values an event may hold. Any
// other field is recorded by name only, so a new one is private by default.
var auditSafeFields = func() map[string]bool {
	m := map[string]bool{}
	for _, f := range strings.Fields(`
		name slug type role email disabled enabled weight label
		team_id user_id service_account_id config_id provider_id upstream_id expires_at
		period limit_usd budgets unlimited_budget budget_ids allowed_models rate_limits rpm tpm
		policy_id budget_mode denied_models provider_budget_ids request_logging
		allow deny required_metadata budget_enforcement default_output_reservation tracing zero_retention
		models deployments model capabilities status server_ids auth_header kind method revision mcp_server_id mcp_tool template targets scope scope_id budget_usd budget_period sources require_two_step mode exempt confirm
		kinds team_ids security_checks model_watch log_retention_days confirm_delete
		backup pay_key_id share key_ids policy_ids daily_cap_usd
		amount_usd used_before_usd starts_at ends_at`) {
		m[f] = true
	}
	return m
}()

// auditNote is what a handler tells the wrapper about a request that has no
// session yet: who is logging in.
type auditNote struct {
	orgID string
	actor store.User // zero when the email matched nobody
}

// noteActor records the org and, when known, the user of a login attempt.
func noteActor(ctx context.Context, orgID string, u store.User) {
	if n, ok := ctx.Value(ctxAudit).(*auditNote); ok {
		n.orgID, n.actor = orgID, u
	}
}

// capped keeps the first max bytes written to it.
type capped struct {
	bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.Len(); room > 0 {
		c.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// teeWriter copies the response body so the new resource's id can be read.
type teeWriter struct {
	http.ResponseWriter
	body capped
}

func (w *teeWriter) Write(b []byte) (int, error) {
	_, _ = w.body.Write(b)
	return w.ResponseWriter.Write(b)
}

func (w *teeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// audited appends an event after next succeeds.
func (a *api) audited(op auditOp, params []string, next handlerFunc) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		note := &auditNote{}
		r = r.WithContext(context.WithValue(r.Context(), ctxAudit, note))
		reqBody := &capped{max: int(a.maxBody)}
		if !op.noBody {
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.TeeReader(r.Body, reqBody), r.Body}
		}
		tw := &teeWriter{ResponseWriter: w, body: capped{max: maxAuditResponse}}
		err := next(tw, r)
		if err != nil && (!op.failures || (asAPIError(err).Code != codeLoginFailed && asAPIError(err).Code != codeInvalidCode)) {
			return err
		}

		p := principalFrom(r.Context())
		actor, orgID := p.User, p.User.OrgID
		if actor.ID == "" {
			actor, orgID = note.actor, note.orgID
		}
		ev := store.AuditEvent{OrgID: orgID, ActorType: actorUser, ActorID: actor.ID,
			Action: op.action, ResourceType: op.resource, IP: a.clientIP(r)}
		if actor.ID == "" {
			ev.ActorType = actorAnonymous
		}

		detail := map[string]any{}
		if actor.Email != "" {
			detail["actor_email"] = actor.Email
		}
		if err != nil {
			detail["outcome"] = "failed"
		}
		var out struct {
			ID      string  `json:"id"`
			Created []idRef `json:"created"`
		}
		_ = json.Unmarshal(tw.body.Bytes(), &out)
		switch {
		case op.resource == "user" && op.noBody:
			ev.ResourceID = actor.ID
		case op.idParam != "":
			ev.ResourceID = r.PathValue(op.idParam)
		case op.resource == "org":
			ev.ResourceID = orgID
		default:
			ev.ResourceID = out.ID
		}
		ids := map[string]string{}
		for _, name := range params {
			if name != op.idParam {
				ids[name] = r.PathValue(name)
			}
		}
		if len(ids) > 0 {
			detail["params"] = ids
		}
		if len(out.Created) > 0 {
			created := make([]string, len(out.Created))
			for i, c := range out.Created {
				created[i] = c.ID
			}
			detail["created"] = created
		}
		addRequestDetail(detail, reqBody.Bytes())
		ev.Detail = encodeDetail(detail)
		a.appendAudit(r.Context(), ev)
		return err
	}
}

type idRef struct {
	ID string `json:"id"`
}

// addRequestDetail adds the names of the fields sent and the values of the
// safe ones.
func addRequestDetail(detail map[string]any, body []byte) {
	var req map[string]any
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if d.Decode(&req) != nil || len(req) == 0 {
		return
	}
	fields := make([]string, 0, len(req))
	changes := map[string]any{}
	for k, v := range req {
		fields = append(fields, k)
		switch {
		case k == "base_url":
			// Where keys are sent matters; anything after the host may be private.
			if s, ok := v.(string); ok {
				if u, err := url.Parse(s); err == nil && u.Host != "" {
					changes[k] = u.Scheme + "://" + u.Host
				}
			}
		case auditSafeFields[k]:
			changes[k] = redact(v)
		}
	}
	slices.Sort(fields)
	detail["fields"] = fields
	if len(changes) > 0 {
		detail["changes"] = changes
	}
}

// redact drops the unsafe keys of a safe field's value and cuts long strings.
func redact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, x := range t {
			if auditSafeFields[k] {
				out[k] = redact(x)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = redact(x)
		}
		return out
	case string:
		if len(t) > maxAuditString {
			return strings.ToValidUTF8(t[:maxAuditString], "") + "..."
		}
	}
	return v
}

// encodeDetail marshals detail, leaving the values out of an oversized one.
func encodeDetail(detail map[string]any) json.RawMessage {
	b, err := json.Marshal(detail)
	if err == nil && len(b) > maxAuditDetail {
		delete(detail, "changes")
		delete(detail, "created")
		detail["truncated"] = true
		b, err = json.Marshal(detail)
	}
	if err != nil {
		return json.RawMessage("{}")
	}
	return b
}

// appendAudit writes ev and prunes old events once a day. The change it
// describes is already committed, so it ignores the client going away and a
// failure can only be logged.
func (a *api) appendAudit(ctx context.Context, ev store.AuditEvent) {
	trace := traceIDFrom(ctx)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditWriteWait)
	defer cancel()
	now := a.now()
	ev.TS = now
	if _, err := a.st.AppendAuditEvent(ctx, ev); err != nil {
		a.log.Error("audit event not recorded", "trace_id", trace, "action", ev.Action,
			"actor_id", ev.ActorID, "resource_id", ev.ResourceID, "error", err)
		return
	}
	last := a.auditPruned.Load()
	if now.UnixNano()-last < int64(auditPruneEvery) || !a.auditPruned.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	if err := a.st.DeleteAuditEventsBefore(ctx, now.Add(-auditRetention)); err != nil {
		a.log.Warn("old audit events not removed", "trace_id", trace, "error", err)
	}
}

type auditEventDTO struct {
	ID           string          `json:"id"`
	Time         time.Time       `json:"time"`
	ActorType    string          `json:"actor_type"`
	ActorID      string          `json:"actor_id"`
	Action       string          `json:"action"`
	ResourceType string          `json:"resource_type"`
	ResourceID   string          `json:"resource_id"`
	IP           string          `json:"ip"`
	Detail       json.RawMessage `json:"detail"`
}

// listAuditEvents returns the caller's org's events, newest first.
func (a *api) listAuditEvents(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	limit, after, err := pageParams(q)
	if err != nil {
		return err
	}
	oldest := a.now().Add(-auditRetention)
	f := store.AuditFilter{OrgID: principalFrom(r.Context()).User.OrgID, Since: oldest, Limit: limit,
		Action: q.Get("action"), ActorID: q.Get("actor_id"),
		ResourceType: q.Get("resource_type"), ResourceID: q.Get("resource_id")}
	for name, dst := range map[string]*time.Time{"since": &f.Since, "until": &f.Until} {
		if v := q.Get(name); v != "" {
			if *dst, err = time.Parse(time.RFC3339, v); err != nil {
				return badRequest(name + " must be an RFC 3339 time")
			}
		}
	}
	if f.Since.Before(oldest) {
		f.Since = oldest
	}
	if after != "" {
		// The cursor is "<unix ms>.<id>" of the last event of the page before.
		ms, id, ok := strings.Cut(after, ".")
		n, err := strconv.ParseInt(ms, 10, 64)
		if !ok || err != nil || id == "" {
			return badRequest("after is not a cursor of this list")
		}
		f.BeforeTS, f.BeforeID = time.UnixMilli(n), id
	}
	// One row more than asked for says whether there is a next page.
	f.Limit = limit + 1
	events, err := a.st.ListAuditEvents(r.Context(), f)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	out := listResponse[auditEventDTO]{Data: []auditEventDTO{}}
	if len(events) > limit {
		events = events[:limit]
		last := events[limit-1]
		next := strconv.FormatInt(last.TS.UnixMilli(), 10) + "." + last.ID
		out.NextAfter = &next
	}
	for _, e := range events {
		out.Data = append(out.Data, auditEventDTO{ID: e.ID, Time: e.TS.UTC(), ActorType: e.ActorType, ActorID: e.ActorID,
			Action: e.Action, ResourceType: e.ResourceType, ResourceID: e.ResourceID, IP: e.IP, Detail: orRaw(e.Detail, "{}")})
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// pathParams returns the {name} segments of a route path.
func pathParams(path string) []string {
	var out []string
	for seg := range strings.SplitSeq(path, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			out = append(out, strings.Trim(seg, "{}"))
		}
	}
	return out
}
