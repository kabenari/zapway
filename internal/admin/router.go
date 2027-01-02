package admin

import (
	"net/http"
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/store"
)

// access says who may call a route: nobody's credentials (accPublic), any live
// session (accSession), or the built-in roles whose bits are set. A route never
// opens to a role by default: every entry in the table names its access.
type access uint8

const (
	accPublic access = 0

	roleAdmin  access = 1 << 0
	roleMember access = 1 << 1
	roleViewer access = 1 << 2
	accSession access = 1 << 3 // any live session, whatever its role

	accAdmin = roleAdmin                           // writes and anything that touches provider keys
	accRead  = roleAdmin | roleViewer              // org-wide reads
	accUse   = roleAdmin | roleMember              // spending: the playground
	accAll   = roleAdmin | roleMember | roleViewer // the catalogue, and reads a member sees scoped
)

// allows reports whether a logged-in user with role may call a route. An
// unknown role gets accSession routes only.
func (a access) allows(role store.Role) bool {
	switch {
	case a&accSession != 0:
		return true
	case role == store.RoleAdmin:
		return a&roleAdmin != 0
	case role == store.RoleMember:
		return a&roleMember != 0
	case role == store.RoleViewer:
		return a&roleViewer != 0
	}
	return false
}

const apiPrefix = "/api/v1"

// route is one API operation. The route table is the single source for mux
// registration and for the OpenAPI parity test.
type route struct {
	Method      string
	Path        string // relative to apiPrefix, Go mux syntax
	OperationID string
	Access      access
	handle      handlerFunc
}

// routes lists every operation. Handlers are method values, so it can be
// called on a zero api to inspect the table.
func (a *api) routes() []route {
	return []route{
		{http.MethodGet, "/openapi.yaml", "getOpenAPI", accPublic, a.getOpenAPI},
		{http.MethodPost, "/auth/login", "login", accPublic, a.login},
		{http.MethodPost, "/security/self-test", "runSelfTest", accAdmin, a.runSelfTest},
		{http.MethodGet, "/security/self-test/prompts", "estimatePromptTest", accAdmin, a.getPromptEstimate},
		{http.MethodPost, "/security/self-test/prompts", "runPromptTest", accAdmin, a.runPromptTest},
		{http.MethodGet, "/protection", "getProtection", accRead, a.writeProtection},
		{http.MethodPut, "/protection", "putProtection", accAdmin, a.putProtection},
		{http.MethodGet, "/keys/{id}/protection", "getKeyProtection", accAll, a.getKeyProtection},
		{http.MethodPut, "/keys/{id}/protection", "putKeyProtection", accAdmin, a.putKeyProtection},
		{http.MethodPost, "/keys/{id}/resume", "resumeKey", accAdmin, a.resumeKey},
		{http.MethodPost, "/traffic/stop", "stopTraffic", accAdmin, a.stopTraffic},
		{http.MethodPost, "/traffic/start", "startTraffic", accAdmin, a.startTraffic},
		{http.MethodGet, "/auth/options", "getAuthOptions", accPublic, a.getAuthOptions},
		{http.MethodPost, "/auth/password-reset", "requestPasswordReset", accPublic, a.requestPasswordReset},
		{http.MethodPost, "/auth/password-reset/confirm", "confirmPasswordReset", accPublic, a.confirmPasswordReset},
		{http.MethodGet, "/auth/two-step", "getTwoStep", accSession, a.getTwoStep},
		{http.MethodPost, "/auth/two-step/setup", "startTwoStep", accSession, a.startTwoStep},
		{http.MethodPost, "/auth/two-step/confirm", "confirmTwoStep", accSession, a.confirmTwoStep},
		{http.MethodPost, "/auth/two-step/recovery-codes", "replaceRecoveryCodes", accSession, a.replaceRecoveryCodes},
		{http.MethodPost, "/auth/two-step/disable", "disableTwoStep", accSession, a.disableTwoStep},
		{http.MethodDelete, "/users/{id}/two-step", "resetUserTwoStep", accAdmin, a.resetUserTwoStep},
		{http.MethodGet, "/security/sign-in", "getSignInSettings", accRead, a.getSignInSettings},
		{http.MethodPut, "/security/sign-in", "putSignInSettings", accAdmin, a.putSignInSettings},
		{http.MethodGet, "/keys/{id}/allowed-sources", "getKeyAllowedSources", accAll, a.getKeySources},
		{http.MethodPut, "/keys/{id}/allowed-sources", "putKeyAllowedSources", accAdmin, a.putKeySources},
		{http.MethodPost, "/auth/logout", "logout", accSession, a.logout},
		{http.MethodGet, "/auth/me", "getMe", accSession, a.me},
		{http.MethodPost, "/auth/password", "changePassword", accSession, a.changePassword},
		{http.MethodGet, "/users", "listUsers", accRead, a.listUsers},
		{http.MethodPost, "/users", "createUser", accAdmin, a.createUser},
		{http.MethodGet, "/users/{id}", "getUser", accRead, a.getUser},
		{http.MethodPatch, "/users/{id}", "updateUser", accAdmin, a.updateUser},
		{http.MethodDelete, "/users/{id}", "deleteUser", accAdmin, a.deleteUser},
		{http.MethodGet, "/teams", "listTeams", accAll, a.listTeams},
		{http.MethodPost, "/teams", "createTeam", accAdmin, a.createTeam},
		{http.MethodGet, "/teams/{id}", "getTeam", accAll, a.getTeam},
		{http.MethodPatch, "/teams/{id}", "updateTeam", accAdmin, a.updateTeam},
		{http.MethodDelete, "/teams/{id}", "deleteTeam", accAdmin, a.deleteTeam},
		{http.MethodGet, "/teams/{id}/members", "listTeamMembers", accAll, a.listTeamMembers},
		{http.MethodPost, "/teams/{id}/members", "addTeamMember", accAdmin, a.addTeamMember},
		{http.MethodDelete, "/teams/{id}/members/{user_id}", "removeTeamMember", accAdmin, a.removeTeamMember},
		{http.MethodGet, "/org/policy", "getOrgPolicy", accRead, a.getOrgPolicy},
		{http.MethodPut, "/org/policy", "putOrgPolicy", accAdmin, a.putOrgPolicy},
		{http.MethodGet, "/teams/{id}/policy", "getTeamPolicy", accAll, a.getTeamPolicy},
		{http.MethodPut, "/teams/{id}/policy", "putTeamPolicy", accAdmin, a.putTeamPolicy},
		{http.MethodGet, "/org/budgets", "listOrgBudgets", accRead, a.listOrgBudgets},
		{http.MethodPut, "/org/budgets/{period}", "putOrgBudget", accAdmin, a.putOrgBudget},
		{http.MethodDelete, "/org/budgets/{period}", "deleteOrgBudget", accAdmin, a.deleteOrgBudget},
		{http.MethodGet, "/teams/{id}/budgets", "listTeamBudgets", accAll, a.listTeamBudgets},
		{http.MethodPut, "/teams/{id}/budgets/{period}", "putTeamBudget", accAdmin, a.putTeamBudget},
		{http.MethodDelete, "/teams/{id}/budgets/{period}", "deleteTeamBudget", accAdmin, a.deleteTeamBudget},
		{http.MethodGet, "/service-accounts", "listServiceAccounts", accAll, a.listServiceAccounts},
		{http.MethodPost, "/service-accounts", "createServiceAccount", accAdmin, a.createServiceAccount},
		{http.MethodGet, "/service-accounts/{id}", "getServiceAccount", accAll, a.getServiceAccount},
		{http.MethodPatch, "/service-accounts/{id}", "updateServiceAccount", accAdmin, a.updateServiceAccount},
		{http.MethodDelete, "/service-accounts/{id}", "deleteServiceAccount", accAdmin, a.deleteServiceAccount},
		{http.MethodGet, "/service-accounts/{id}/policy", "getServiceAccountPolicy", accAll, a.getServiceAccountPolicy},
		{http.MethodPut, "/service-accounts/{id}/policy", "putServiceAccountPolicy", accAdmin, a.putServiceAccountPolicy},
		{http.MethodGet, "/service-accounts/{id}/budgets", "listServiceAccountBudgets", accAll, a.listServiceAccountBudgets},
		{http.MethodPut, "/service-accounts/{id}/budgets/{period}", "putServiceAccountBudget", accAdmin, a.putServiceAccountBudget},
		{http.MethodDelete, "/service-accounts/{id}/budgets/{period}", "deleteServiceAccountBudget", accAdmin, a.deleteServiceAccountBudget},
		{http.MethodGet, "/provider-types", "listProviderTypes", accRead, a.listProviderTypes},
		{http.MethodGet, "/providers", "listProviders", accRead, a.listProviders},
		{http.MethodPost, "/providers", "createProvider", accAdmin, a.createProvider},
		{http.MethodGet, "/providers/{id}", "getProvider", accRead, a.getProvider},
		{http.MethodPatch, "/providers/{id}", "updateProvider", accAdmin, a.updateProvider},
		{http.MethodDelete, "/providers/{id}", "deleteProvider", accAdmin, a.deleteProvider},
		{http.MethodGet, "/providers/{id}/credentials", "listCredentials", accAdmin, a.listCredentials},
		{http.MethodPost, "/providers/{id}/credentials", "createCredential", accAdmin, a.createCredential},
		{http.MethodPatch, "/providers/{id}/credentials/{cred_id}", "updateCredential", accAdmin, a.updateCredential},
		{http.MethodDelete, "/providers/{id}/credentials/{cred_id}", "deleteCredential", accAdmin, a.deleteCredential},
		{http.MethodGet, "/models", "listModels", accAll, a.listModels},
		{http.MethodPost, "/models", "createModel", accAdmin, a.createModel},
		{http.MethodGet, "/models/{id}", "getModel", accAll, a.getModel},
		{http.MethodPatch, "/models/{id}", "updateModel", accAdmin, a.updateModel},
		{http.MethodDelete, "/models/{id}", "deleteModel", accAdmin, a.deleteModel},
		{http.MethodPost, "/models/{id}/test", "testModel", accAdmin, a.testModel},
		{http.MethodGet, "/keys", "listKeys", accAll, a.listKeys},
		{http.MethodPost, "/keys", "createKey", accAdmin, a.createKey},
		{http.MethodGet, "/keys/{id}", "getKey", accAll, a.getKey},
		{http.MethodPatch, "/keys/{id}", "updateKey", accAdmin, a.updateKey},
		{http.MethodDelete, "/keys/{id}", "deleteKey", accAdmin, a.deleteKey},
		{http.MethodGet, "/providers/{id}/limits", "getProviderLimits", accAdmin, a.getProviderLimits},
		{http.MethodPut, "/providers/{id}/limits", "putProviderLimits", accAdmin, a.putProviderLimits},
		{http.MethodPut, "/providers/{id}/credentials/{cred_id}/limits", "putCredentialLimits", accAdmin, a.putCredentialLimits},
		{http.MethodGet, "/providers/{id}/commitment", "getProviderCommitment", accRead, a.getProviderCommitment},
		{http.MethodPut, "/providers/{id}/commitment", "putProviderCommitment", accAdmin, a.putProviderCommitment},
		{http.MethodDelete, "/providers/{id}/commitment", "deleteProviderCommitment", accAdmin, a.deleteProviderCommitment},
		{http.MethodPost, "/providers/{id}/test", "testConnection", accAdmin, a.testConnection},
		{http.MethodGet, "/providers/{id}/upstream-models", "listUpstreamModels", accAdmin, a.listUpstreamModels},
		{http.MethodPost, "/providers/{id}/models/import", "importModels", accAdmin, a.importModels},
		{http.MethodGet, "/keys/{id}/policy", "getKeyPolicy", accAll, a.getKeyPolicy},
		{http.MethodPut, "/keys/{id}/policy", "putKeyPolicy", accAdmin, a.putKeyPolicy},
		{http.MethodPut, "/keys/{id}/limits", "putKeyLimits", accAdmin, a.putKeyLimits},
		{http.MethodGet, "/keys/{id}/budgets", "listKeyBudgets", accAll, a.listKeyBudgets},
		{http.MethodPut, "/keys/{id}/budgets/{period}", "putKeyBudget", accAdmin, a.putKeyBudget},
		{http.MethodDelete, "/keys/{id}/budgets/{period}", "deleteKeyBudget", accAdmin, a.deleteKeyBudget},
		{http.MethodGet, "/limit-policies", "listLimitPolicies", accAll, a.listLimitPolicies},
		{http.MethodPost, "/limit-policies", "createLimitPolicy", accAdmin, a.createLimitPolicy},
		{http.MethodGet, "/limit-policies/{id}", "getLimitPolicy", accAll, a.getLimitPolicy},
		{http.MethodPut, "/limit-policies/{id}", "updateLimitPolicy", accAdmin, a.updateLimitPolicy},
		{http.MethodDelete, "/limit-policies/{id}", "deleteLimitPolicy", accAdmin, a.deleteLimitPolicy},
		{http.MethodGet, "/policy-requests", "listPolicyRequests", accAdmin, a.listPolicyRequests},
		{http.MethodGet, "/keys/{id}/policy-requests", "listKeyPolicyRequests", accAll, a.listKeyPolicyRequests},
		{http.MethodPost, "/keys/{id}/policy-requests", "createPolicyRequest", accUse, a.createPolicyRequest},
		{http.MethodPost, "/keys/{id}/policy-requests/{request_id}/approve", "approvePolicyRequest", accAdmin, a.approvePolicyRequest},
		{http.MethodPost, "/keys/{id}/policy-requests/{request_id}/reject", "rejectPolicyRequest", accAdmin, a.rejectPolicyRequest},
		{http.MethodGet, "/keys/{id}/limits", "getKeyLimits", accAll, a.getKeyLimits},
		{http.MethodGet, "/keys/{id}/usage", "getKeyUsage", accAll, a.getKeyUsage},
		{http.MethodGet, "/keys/{id}/requests", "listKeyRequests", accAll, a.listKeyRequests},
		{http.MethodGet, "/analytics/requests", "listRecentRequests", accRead, a.listRecentRequests},
		{http.MethodGet, "/shared-budgets", "listSharedBudgets", accRead, a.listSharedBudgets},
		{http.MethodPost, "/shared-budgets", "createSharedBudget", accAdmin, a.createSharedBudget},
		{http.MethodGet, "/shared-budgets/{id}", "getSharedBudget", accRead, a.getSharedBudget},
		{http.MethodPatch, "/shared-budgets/{id}", "updateSharedBudget", accAdmin, a.updateSharedBudget},
		{http.MethodDelete, "/shared-budgets/{id}", "deleteSharedBudget", accAdmin, a.deleteSharedBudget},
		{http.MethodPut, "/shared-budgets/{id}/{period}", "putSharedBudgetPeriod", accAdmin, a.putSharedBudgetPeriod},
		{http.MethodDelete, "/shared-budgets/{id}/{period}", "deleteSharedBudgetPeriod", accAdmin, a.deleteSharedBudgetPeriod},
		{http.MethodGet, "/configs", "listConfigs", accRead, a.listConfigs},
		{http.MethodPost, "/configs", "createConfig", accAdmin, a.createConfig},
		{http.MethodGet, "/configs/{id}", "getConfig", accRead, a.getConfig},
		{http.MethodPatch, "/configs/{id}", "updateConfig", accAdmin, a.updateConfig},
		{http.MethodDelete, "/configs/{id}", "deleteConfig", accAdmin, a.deleteConfig},
		{http.MethodGet, "/aliases", "listAliases", accAll, a.listAliases},
		{http.MethodPost, "/aliases", "createAlias", accAdmin, a.createAlias},
		{http.MethodPatch, "/aliases/{id}", "updateAlias", accAdmin, a.updateAlias},
		{http.MethodDelete, "/aliases/{id}", "deleteAlias", accAdmin, a.deleteAlias},
		{http.MethodGet, "/model-deployments", "listModelDeployments", accAll, a.listDeployments},
		{http.MethodPost, "/model-deployments", "createModelDeployment", accAdmin, a.createDeployment},
		{http.MethodPatch, "/model-deployments/{id}", "updateModelDeployment", accAdmin, a.updateDeployment},
		{http.MethodDelete, "/model-deployments/{id}", "deleteModelDeployment", accAdmin, a.deleteDeployment},
		{http.MethodPost, "/apply", "apply", accAdmin, a.apply},
		{http.MethodGet, "/analytics/usage", "getUsageAnalytics", accRead, a.getUsageAnalytics},
		{http.MethodGet, "/analytics/usage.csv", "exportUsageCSV", accRead, a.exportUsageCSV},
		{http.MethodGet, "/analytics/budgets", "listBudgetStatus", accRead, a.listBudgetStatus},
		// Logged bodies are what users typed, and a team key's rows mix several
		// people's prompts: admins only.
		{http.MethodGet, "/logs", "listLogs", accAdmin, a.listLogs},
		{http.MethodGet, "/logs/{trace_id}", "getLog", accAdmin, a.getLog},
		// Events carry emails and addresses: admins only.
		{http.MethodGet, "/audit", "listAuditEvents", accAdmin, a.listAuditEvents},
		// Findings name keys and their spend: org-wide reads.
		{http.MethodGet, "/security/findings", "listSecurityFindings", accRead, a.listSecurityFindings},
		{http.MethodPatch, "/security/findings/{id}", "updateSecurityFinding", accAdmin, a.updateSecurityFinding},
		{http.MethodGet, "/security/advisories", "getAdvisories", accRead, a.getAdvisories},
		{http.MethodPut, "/security/advisories", "putAdvisories", accAdmin, a.putAdvisories},
		{http.MethodGet, "/alert-channels", "listAlertChannels", accRead, a.listAlertChannels},
		{http.MethodPost, "/alert-channels", "createAlertChannel", accAdmin, a.createAlertChannel},
		{http.MethodGet, "/alert-channels/{id}", "getAlertChannel", accRead, a.getAlertChannel},
		{http.MethodPatch, "/alert-channels/{id}", "updateAlertChannel", accAdmin, a.updateAlertChannel},
		{http.MethodDelete, "/alert-channels/{id}", "deleteAlertChannel", accAdmin, a.deleteAlertChannel},
		{http.MethodPost, "/alert-channels/{id}/test", "testAlertChannel", accAdmin, a.testAlertChannel},
		{http.MethodPost, "/alert-channels/{id}/signing-secret", "rotateAlertSigningSecret", accAdmin, a.rotateAlertSigningSecret},
		{http.MethodGet, "/alert-history", "listAlertHistory", accRead, a.listAlertHistory},
		{http.MethodGet, "/request-types/settings", "getRequestTypes", accRead, a.getRequestTypes},
		{http.MethodPut, "/request-types/settings", "putRequestTypes", accAdmin, a.putRequestTypes},
		{http.MethodGet, "/request-types/models", "listRequestTypeModels", accRead, a.listRequestTypeModels},
		{http.MethodGet, "/request-types/estimate", "estimateRequestTypes", accRead, a.estimateRequestTypes},
		{http.MethodGet, "/request-types/summary", "getRequestTypeSummary", accRead, a.getRequestTypeSummary},
		{http.MethodPost, "/request-types/try", "tryRequestType", accAdmin, a.tryRequestType},
		{http.MethodPost, "/request-types/accuracy", "checkRequestTypeAccuracy", accAdmin, a.checkRequestTypeAccuracy},
		{http.MethodGet, "/request-types/picks", "listRoutePicks", accRead, a.listRoutePicks},
		{http.MethodGet, "/request-types/picks/summary", "getRoutePickSummary", accRead, a.getRoutePickSummary},
		{http.MethodGet, "/settings", "getSettings", accRead, a.getSettings},
		{http.MethodPut, "/settings", "putSettings", accAdmin, a.putSettings},
		{http.MethodGet, "/settings/log-retention/preview", "previewLogRetention", accRead, a.previewLogRetention},
		{http.MethodGet, "/model-watch", "getModelWatch", accRead, a.getModelWatch},
		{http.MethodPut, "/model-watch/feed", "putModelFeed", accAdmin, a.putModelFeed},
		{http.MethodGet, "/playground/info", "getPlaygroundInfo", accAll, a.getPlaygroundInfo},
		{http.MethodGet, "/skill-runs", "listSkillRuns", accUse, a.listSkillRuns},
		{http.MethodPost, "/skill-runs", "createSkillRun", accUse, a.createSkillRun},
		{http.MethodGet, "/skill-runs/{id}", "getSkillRun", accUse, a.getSkillRun},
		{http.MethodDelete, "/skill-runs/{id}", "deleteSkillRun", accUse, a.deleteSkillRun},
		{http.MethodPost, "/skill-runs/{id}/cancel", "cancelSkillRun", accUse, a.cancelSkillRun},
		{http.MethodGet, "/keys/{id}/skill-triggers", "listSkillTriggers", accUse, a.listSkillTriggers},
		{http.MethodPost, "/keys/{id}/skill-triggers", "createSkillTrigger", accUse, a.createSkillTrigger},
		{http.MethodDelete, "/keys/{id}/skill-triggers/{trigger_id}", "deleteSkillTrigger", accUse, a.deleteSkillTrigger},
		{http.MethodPut, "/keys/{id}/skills-allowed", "putKeySkillsAllowed", accAdmin, a.putKeySkillsAllowed},
		{http.MethodGet, "/default-skills", "listDefaultSkills", accUse, a.listDefaultSkills},
		{http.MethodPost, "/default-skills/{name}", "addDefaultSkill", accAdmin, a.addDefaultSkill},
		{http.MethodGet, "/skills", "listSkills", accAll, a.listSkills},
		{http.MethodPost, "/skills", "createSkill", accUse, a.createSkill},
		{http.MethodPost, "/skill-imports", "importSkill", accUse, a.importSkill},
		{http.MethodGet, "/skills/{id}", "getSkill", accAll, a.getSkill},
		{http.MethodDelete, "/skills/{id}", "deleteSkill", accUse, a.deleteSkill},
		{http.MethodPost, "/skills/{id}/versions", "createSkillVersion", accUse, a.createSkillVersion},
		{http.MethodPost, "/skills/{id}/versions/{version}/submit", "submitSkillVersion", accUse, a.submitSkillVersion},
		{http.MethodPost, "/skills/{id}/versions/{version}/approve", "approveSkillVersion", accAdmin, a.approveSkillVersion},
		{http.MethodPost, "/skills/{id}/versions/{version}/reject", "rejectSkillVersion", accAdmin, a.rejectSkillVersion},
		{http.MethodPost, "/skills/{id}/versions/{version}/test", "testSkillVersion", accUse, a.testSkillVersion},
		{http.MethodGet, "/skills/{id}/versions/{version}/export", "exportSkillVersion", accAll, a.exportSkillVersion},
		{http.MethodGet, "/tools", "listTools", accAll, a.listTools},
		{http.MethodPost, "/tools", "createTool", accUse, a.createTool},
		{http.MethodPut, "/tools/{id}", "updateTool", accUse, a.updateTool},
		{http.MethodDelete, "/tools/{id}", "deleteTool", accUse, a.deleteTool},
		{http.MethodPost, "/tools/{id}/approve", "approveTool", accAdmin, a.approveTool},
		{http.MethodPost, "/tools/{id}/reject", "rejectTool", accAdmin, a.rejectTool},
		{http.MethodGet, "/tool-servers", "listToolServers", accUse, a.listToolServers},
		{http.MethodGet, "/datasets", "listDatasets", accUse, a.listDatasets},
		{http.MethodPost, "/datasets", "createDataset", accUse, a.createDataset},
		{http.MethodGet, "/datasets/{id}", "getDataset", accUse, a.getDataset},
		{http.MethodDelete, "/datasets/{id}", "deleteDataset", accUse, a.deleteDataset},
		{http.MethodPost, "/datasets/{id}/versions", "createDatasetVersion", accUse, a.createDatasetVersion},
		{http.MethodGet, "/datasets/{id}/versions/{version}", "getDatasetRows", accUse, a.getDatasetRows},
		{http.MethodGet, "/benchmarks", "listBenchmarks", accUse, a.listBenchmarks},
		{http.MethodPost, "/benchmarks", "createBenchmark", accUse, a.createBenchmark},
		{http.MethodPost, "/benchmarks/estimate", "estimateBenchmark", accUse, a.estimateBenchmark},
		{http.MethodGet, "/benchmarks/{id}", "getBenchmark", accUse, a.getBenchmark},
		{http.MethodDelete, "/benchmarks/{id}", "deleteBenchmark", accUse, a.deleteBenchmark},
		{http.MethodPost, "/benchmarks/{id}/cancel", "cancelBenchmark", accUse, a.cancelBenchmark},
		{http.MethodGet, "/benchmarks/{id}/export", "exportBenchmark", accUse, a.exportBenchmark},
		{http.MethodGet, "/mcp-servers", "listMCPServers", accRead, a.listMCPServers},
		{http.MethodPost, "/mcp-servers", "createMCPServer", accAdmin, a.createMCPServer},
		{http.MethodPatch, "/mcp-servers/{id}", "updateMCPServer", accAdmin, a.updateMCPServer},
		{http.MethodDelete, "/mcp-servers/{id}", "deleteMCPServer", accAdmin, a.deleteMCPServer},
		{http.MethodGet, "/keys/{id}/mcp-servers", "getKeyMCPServers", accAll, a.getKeyMCPServers},
		{http.MethodPut, "/keys/{id}/mcp-servers", "putKeyMCPServers", accAdmin, a.putKeyMCPServers},
		{http.MethodGet, "/guardrail-templates", "listGuardrailTemplates", accRead, a.listGuardrailTemplates},
		{http.MethodGet, "/guardrails/kinds", "listGuardrailKinds", accRead, a.listGuardrailKinds},
		{http.MethodGet, "/guardrails", "listGuardrails", accRead, a.listGuardrails},
		{http.MethodPost, "/guardrails", "createGuardrail", accAdmin, a.createGuardrail},
		{http.MethodPost, "/guardrails/try", "tryGuardrail", accAdmin, a.tryGuardrail},
		{http.MethodGet, "/guardrails/{id}", "getGuardrail", accRead, a.getGuardrail},
		{http.MethodPatch, "/guardrails/{id}", "updateGuardrail", accAdmin, a.updateGuardrail},
		{http.MethodDelete, "/guardrails/{id}", "deleteGuardrail", accAdmin, a.deleteGuardrail},
		{http.MethodGet, "/guardrails/{id}/hits", "getGuardrailHits", accRead, a.getGuardrailHits},
		{http.MethodGet, "/keys/{id}/guardrails", "getKeyGuardrails", accAll, a.getKeyGuardrails},
		{http.MethodGet, "/playground/mcp/tools", "listPlaygroundTools", accUse, a.listPlaygroundTools},
		{http.MethodPost, "/playground/mcp/call", "callPlaygroundTool", accUse, a.callPlaygroundTool},
		{http.MethodPost, "/playground/mcp/chat", "runPlaygroundToolChat", accUse, a.runPlaygroundToolChat},
		{http.MethodPost, "/playground/run", "runPlayground", accUse, a.runPlayground},
		{http.MethodPost, "/playground/embed", "runPlaygroundEmbedding", accUse, a.runPlaygroundEmbedding},
	}
}

// apiMux registers every route, plus a catch-all under /api/ that answers a
// known path with the wrong method as 405 and anything else as 404, both as
// JSON.
func (a *api) apiMux() http.Handler {
	mux := http.NewServeMux()
	rs := a.routes()
	for _, rt := range rs {
		handle := rt.handle
		if op, ok := auditedOps[rt.OperationID]; ok {
			handle = a.audited(op, pathParams(rt.Path), handle)
		}
		h := a.serve(handle)
		if rt.Access != accPublic {
			h = a.authenticate(rt.Access, unenrolledOps[rt.OperationID], h)
		}
		mux.Handle(rt.Method+" "+apiPrefix+rt.Path, h)
	}
	mux.Handle("/api/", a.serve(func(w http.ResponseWriter, r *http.Request) error {
		var allow []string
		for _, rt := range rs {
			if pathMatches(apiPrefix+rt.Path, r.URL.Path) && !slices.Contains(allow, rt.Method) {
				allow = append(allow, rt.Method)
			}
		}
		if len(allow) == 0 {
			return notFound()
		}
		slices.Sort(allow)
		w.Header().Set("Allow", strings.Join(allow, ", "))
		return apiError{Status: http.StatusMethodNotAllowed, Code: codeMethodNotAllowed, Message: "method not allowed for this path"}
	}))
	return mux
}

// pathMatches reports whether path fits a mux pattern whose {name} segments
// match any single non-empty segment.
func pathMatches(pattern, path string) bool {
	ps, xs := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(ps) != len(xs) {
		return false
	}
	for i := range ps {
		if strings.HasPrefix(ps[i], "{") && strings.HasSuffix(ps[i], "}") {
			if xs[i] == "" {
				return false
			}
			continue
		}
		if ps[i] != xs[i] {
			return false
		}
	}
	return true
}
