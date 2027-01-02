package admin_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/admin"
)

const userPassword = "another horse battery staple"

// addUser creates a user over the API and returns its id and a live session.
func (f *fx) addUser(email, role string) (id, token string) {
	f.t.Helper()
	id = f.must(f.do("POST", apiBase+"/users", map[string]any{
		"email": email, "name": role, "role": role, "password": userPassword,
	}), 201)
	return id, f.newSession(id)
}

func (f *fx) as(token, method, path string, body any) resp {
	f.t.Helper()
	return f.send(req{method: method, path: path, token: token, body: body})
}

// roleMatrix is the whole access decision, written out by hand so that a new
// route, or a changed one, fails TestRoleMatrix until someone decides here.
// a = admin, m = member, v = viewer; "public" needs no session.
var roleMatrix = map[string]string{
	"runSelfTest": "a", "estimatePromptTest": "a", "runPromptTest": "a",
	"getProtection": "av", "putProtection": "a", "getKeyProtection": "amv", "putKeyProtection": "a", "resumeKey": "a",
	"stopTraffic": "a", "startTraffic": "a",
	"getAuthOptions": "public", "requestPasswordReset": "public", "confirmPasswordReset": "public",
	"getTwoStep": "amv", "startTwoStep": "amv", "confirmTwoStep": "amv", "replaceRecoveryCodes": "amv",
	"disableTwoStep": "amv", "resetUserTwoStep": "a", "getSignInSettings": "av", "putSignInSettings": "a",
	"getKeyAllowedSources": "amv", "putKeyAllowedSources": "a",
	"testModel": "a", "runPlaygroundEmbedding": "am",

	"getOpenAPI": "public", "login": "public",
	"logout": "amv", "getMe": "amv", "changePassword": "amv",

	"listUsers": "av", "createUser": "a", "getUser": "av", "updateUser": "a", "deleteUser": "a",
	"listTeams": "amv", "createTeam": "a", "getTeam": "amv", "updateTeam": "a", "deleteTeam": "a",
	"listTeamMembers": "amv", "addTeamMember": "a", "removeTeamMember": "a",

	"listOrgBudgets": "av", "putOrgBudget": "a", "deleteOrgBudget": "a",
	"listTeamBudgets": "amv", "putTeamBudget": "a", "deleteTeamBudget": "a",

	"listSharedBudgets": "av", "createSharedBudget": "a", "getSharedBudget": "av",
	"updateSharedBudget": "a", "deleteSharedBudget": "a",
	"putSharedBudgetPeriod": "a", "deleteSharedBudgetPeriod": "a",

	"listServiceAccounts": "amv", "createServiceAccount": "a", "getServiceAccount": "amv",
	"updateServiceAccount": "a", "deleteServiceAccount": "a",
	"getServiceAccountPolicy": "amv", "putServiceAccountPolicy": "a",
	"listServiceAccountBudgets": "amv", "putServiceAccountBudget": "a", "deleteServiceAccountBudget": "a",

	"getRequestTypes": "av", "putRequestTypes": "a", "listRequestTypeModels": "av",
	"estimateRequestTypes": "av", "getRequestTypeSummary": "av",
	"tryRequestType": "a", "checkRequestTypeAccuracy": "a",
	"listRoutePicks": "av", "getRoutePickSummary": "av",

	"listProviderTypes": "av", "listProviders": "av", "createProvider": "a", "getProvider": "av",
	"updateProvider": "a", "deleteProvider": "a",
	"getProviderLimits": "a", "putProviderLimits": "a", "putCredentialLimits": "a",
	"getProviderCommitment": "av", "putProviderCommitment": "a", "deleteProviderCommitment": "a",
	"listCredentials": "a", "createCredential": "a", "updateCredential": "a", "deleteCredential": "a",
	"apply": "a", "testConnection": "a", "listUpstreamModels": "a", "importModels": "a",

	"listModels": "amv", "createModel": "a", "getModel": "amv", "updateModel": "a", "deleteModel": "a",

	"listKeys": "amv", "createKey": "a", "getKey": "amv", "updateKey": "a", "deleteKey": "a",
	"getKeyPolicy": "amv", "putKeyPolicy": "a", "putKeyLimits": "a",
	"listKeyBudgets": "amv", "putKeyBudget": "a", "deleteKeyBudget": "a",

	"listConfigs": "av", "createConfig": "a", "getConfig": "av", "updateConfig": "a", "deleteConfig": "a",
	"listAliases": "amv", "createAlias": "a", "updateAlias": "a", "deleteAlias": "a",
	"listModelDeployments": "amv", "createModelDeployment": "a", "updateModelDeployment": "a", "deleteModelDeployment": "a",

	"getUsageAnalytics": "av", "exportUsageCSV": "av", "listBudgetStatus": "av",

	"getPlaygroundInfo": "amv", "runPlayground": "am",

	"listLimitPolicies": "amv", "createLimitPolicy": "a", "getLimitPolicy": "amv",
	"updateLimitPolicy": "a", "deleteLimitPolicy": "a",
	"listPolicyRequests": "a", "listKeyPolicyRequests": "amv", "createPolicyRequest": "am",
	"approvePolicyRequest": "a", "rejectPolicyRequest": "a",
	"getKeyLimits": "amv", "getKeyUsage": "amv", "listKeyRequests": "amv", "listRecentRequests": "av",

	"getOrgPolicy": "av", "putOrgPolicy": "a", "getTeamPolicy": "amv", "putTeamPolicy": "a",
	"listLogs": "a", "getLog": "a", "listAuditEvents": "a",
	"listSecurityFindings": "av", "updateSecurityFinding": "a",
	"getAdvisories": "av", "putAdvisories": "a",
	"getModelWatch": "av", "putModelFeed": "a",
	"listAlertChannels": "av", "createAlertChannel": "a", "getAlertChannel": "av", "updateAlertChannel": "a",
	"deleteAlertChannel": "a", "testAlertChannel": "a", "rotateAlertSigningSecret": "a", "listAlertHistory": "av",
	"getSettings": "av", "putSettings": "a", "previewLogRetention": "av",

	"listSkills": "amv", "createSkill": "am", "importSkill": "am", "getSkill": "amv", "deleteSkill": "am",
	"createSkillVersion": "am", "submitSkillVersion": "am", "approveSkillVersion": "a", "rejectSkillVersion": "a",
	"testSkillVersion": "am", "exportSkillVersion": "amv",

	"listMCPServers": "av", "createMCPServer": "a", "updateMCPServer": "a", "deleteMCPServer": "a",
	"getKeyMCPServers": "amv", "putKeyMCPServers": "a",
	"listTools": "amv", "createTool": "am", "updateTool": "am", "deleteTool": "am",
	"approveTool": "a", "rejectTool": "a", "listToolServers": "am",
	"listSkillRuns": "am", "createSkillRun": "am", "getSkillRun": "am", "deleteSkillRun": "am", "cancelSkillRun": "am",
	"listSkillTriggers": "am", "createSkillTrigger": "am", "deleteSkillTrigger": "am", "putKeySkillsAllowed": "a",
	"listDefaultSkills": "am", "addDefaultSkill": "a",
	"listDatasets": "am", "createDataset": "am", "getDataset": "am", "deleteDataset": "am",
	"listGuardrailTemplates": "av", "listGuardrailKinds": "av", "listGuardrails": "av", "createGuardrail": "a", "tryGuardrail": "a",
	"getGuardrail": "av", "updateGuardrail": "a", "deleteGuardrail": "a", "getGuardrailHits": "av",
	"getKeyGuardrails":     "amv",
	"createDatasetVersion": "am", "getDatasetRows": "am",
	"listBenchmarks": "am", "createBenchmark": "am", "estimateBenchmark": "am", "getBenchmark": "am",
	"deleteBenchmark": "am", "cancelBenchmark": "am", "exportBenchmark": "am",
	"listPlaygroundTools": "am", "callPlaygroundTool": "am", "runPlaygroundToolChat": "am",
}

// concretePath fills every {name} of a route pattern with an id that matches
// nothing, so an allowed destructive call changes no data.
func concretePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if strings.HasPrefix(s, "{") {
			parts[i] = "nothing"
		}
	}
	return apiBase + strings.Join(parts, "/")
}

func TestRoleMatrix(t *testing.T) {
	f := newFx(t)
	ids := map[string]string{"a": f.adminID}
	ids["m"], _ = f.addUser("member@example.com", "member")
	ids["v"], _ = f.addUser("viewer@example.com", "viewer")
	names := map[string]string{"a": "admin", "m": "member", "v": "viewer"}

	seen := map[string]bool{}
	for _, rt := range admin.Routes() {
		seen[rt.OperationID] = true
		want, ok := roleMatrix[rt.OperationID]
		if !ok {
			t.Errorf("%s has no role decision in roleMatrix", rt.OperationID)
			continue
		}
		path := concretePath(rt.Path)
		if want == "public" {
			if !rt.Public {
				t.Errorf("%s should be public", rt.OperationID)
			}
			continue
		}
		if r := f.send(req{method: rt.Method, path: path}); r.Code != http.StatusUnauthorized {
			t.Errorf("%s without a session = %d, want 401", rt.OperationID, r.Code)
		}
		for letter, id := range ids {
			// A fresh session per call: logout revokes the one it is given.
			r := f.as(f.newSession(id), rt.Method, path, nil)
			allowed := strings.Contains(want, letter)
			switch {
			case r.Code == http.StatusUnauthorized:
				t.Errorf("%s as %s = 401 with a live session", rt.OperationID, names[letter])
			case allowed && r.Code == http.StatusForbidden:
				t.Errorf("%s as %s = 403, want allowed", rt.OperationID, names[letter])
			case !allowed && (r.Code != http.StatusForbidden || r.errCode(t) != "forbidden"):
				t.Errorf("%s as %s = %d %s, want 403 forbidden", rt.OperationID, names[letter], r.Code, r.Body)
			}
		}
	}
	for op := range roleMatrix {
		if !seen[op] {
			t.Errorf("roleMatrix names %s, which is not a route", op)
		}
	}
}

// forgedHeaders are the names proxies and other gateways use to assert identity.
func forgedHeaders(userID, orgID, email string) http.Header {
	h := http.Header{}
	for _, n := range []string{"X-User", "X-User-Id", "X-User-Email", "X-Forwarded-User", "X-Forwarded-Email",
		"X-Forwarded-Preferred-Username", "X-Remote-User", "Remote-User", "X-Auth-Request-User", "X-Auth-Request-Email",
		"X-Webauth-User", "X-Gw-User", "X-Zapway-User"} {
		h.Set(n, userID)
	}
	h.Set("X-Goog-Authenticated-User-Email", "accounts.google.com:"+email)
	h.Set("Cf-Access-Authenticated-User-Email", email)
	h.Set("X-Amzn-Oidc-Identity", userID)
	for _, n := range []string{"X-Role", "X-User-Role", "X-Gw-Role", "X-Zapway-Role", "X-Forwarded-Groups", "X-Auth-Request-Groups"} {
		h.Set(n, "admin")
	}
	h.Set("X-Org-Id", orgID)
	h.Set("X-Team-Id", "team_forged")
	return h
}

func TestForgedIdentityHeadersIgnored(t *testing.T) {
	f := newFx(t)
	viewerID, viewer := f.addUser("viewer@example.com", "viewer")
	forged := forgedHeaders(f.adminID, f.orgID, adminEmail)

	// Without a session, headers log nobody in.
	for _, rt := range admin.Routes() {
		if rt.Public {
			continue
		}
		r := f.send(req{method: rt.Method, path: concretePath(rt.Path), header: forged})
		if r.Code != http.StatusUnauthorized {
			t.Errorf("%s with forged headers only = %d, want 401", rt.OperationID, r.Code)
		}
	}

	// With a viewer's session, they neither change the user nor raise the role.
	r := f.send(req{method: "GET", path: apiBase + "/auth/me", token: viewer, header: forged})
	var me struct{ ID, Role, Email string }
	r.JSON(t, &me)
	if r.Code != 200 || me.ID != viewerID || me.Role != "viewer" {
		t.Errorf("me = %d %+v, want the viewer", r.Code, me)
	}
	body := map[string]any{"email": "x@example.com", "name": "x", "role": "admin", "password": userPassword}
	if r := f.send(req{method: "POST", path: apiBase + "/users", token: viewer, header: forged, body: body}); r.Code != 403 {
		t.Errorf("viewer with forged headers creating a user = %d, want 403", r.Code)
	}
}

// The admin plane reads these request headers and no other; none of them says
// who the caller is. Authorization carries the session token, which the server
// checks. A new header read has to be added here on purpose.
func TestAdminReadsNoIdentityHeader(t *testing.T) {
	allowed := []string{"Authorization", "Content-Type", "Origin", "Sec-Fetch-Mode"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	authFiles, err := filepath.Glob("../auth/*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	reads := 0
	for _, file := range append(files, authFiles...) {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			// Matches <x>.Header.<Get|Values>(name) and <x>.Header[name].
			var name ast.Expr
			var header ast.Expr
			switch e := n.(type) {
			case *ast.CallExpr:
				sel, ok := e.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Get" && sel.Sel.Name != "Values") || len(e.Args) != 1 {
					return true
				}
				header, name = sel.X, e.Args[0]
			case *ast.IndexExpr:
				header, name = e.X, e.Index
			default:
				return true
			}
			if sel, ok := header.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Header" {
				return true
			}
			reads++
			lit, ok := name.(*ast.BasicLit)
			if !ok {
				t.Errorf("%s: a request header is read by a computed name", fset.Position(n.Pos()))
				return true
			}
			if v, _ := strconv.Unquote(lit.Value); !slices.Contains(allowed, v) {
				t.Errorf("%s: reads header %q", fset.Position(n.Pos()), v)
			}
			return true
		})
	}
	if reads < len(allowed) {
		t.Errorf("found %d header reads; the scan is not matching", reads)
	}
}

type listOf struct {
	Data []struct {
		ID     string `json:"id"`
		UserID string `json:"user_id"`
		Email  string `json:"email"`
	} `json:"data"`
}

func ids(t *testing.T, r resp) []string {
	t.Helper()
	var l listOf
	r.JSON(t, &l)
	out := []string{}
	for _, d := range l.Data {
		out = append(out, d.ID)
	}
	slices.Sort(out)
	return out
}

func sorted(s ...string) []string { slices.Sort(s); return s }

func TestMemberSeesOnlyOwnKeysAndTeams(t *testing.T) {
	f := newFx(t)
	alice, aliceTok := f.addUser("alice@example.com", "member")
	bob, _ := f.addUser("bob@example.com", "member")
	mine := f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "mine"}), 201)
	other := f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "other"}), 201)
	for team, user := range map[string]string{mine: alice, other: bob} {
		f.must(f.do("POST", apiBase+"/teams/"+team+"/members", map[string]any{"user_id": user}), 201)
	}
	key := func(body map[string]any) string {
		return f.must(f.do("POST", apiBase+"/keys", keyBody("k", body)), 201)
	}
	own := key(map[string]any{"user_id": alice})
	ownInOtherTeam := key(map[string]any{"user_id": alice, "team_id": other})
	teamKey := key(map[string]any{"team_id": mine})
	bobKey := key(map[string]any{"user_id": bob})
	bobInMyTeam := key(map[string]any{"user_id": bob, "team_id": mine})
	otherTeamKey := key(map[string]any{"team_id": other})
	adminKey := key(map[string]any{})

	if got, want := ids(t, f.as(aliceTok, "GET", apiBase+"/keys", nil)), sorted(own, ownInOtherTeam, teamKey); !slices.Equal(got, want) {
		t.Errorf("alice's keys = %v, want %v", got, want)
	}
	for _, id := range []string{bobKey, bobInMyTeam, otherTeamKey, adminKey} {
		for _, p := range []string{"", "/policy", "/budgets"} {
			if r := f.as(aliceTok, "GET", apiBase+"/keys/"+id+p, nil); r.Code != 404 {
				t.Errorf("alice GET another's key %s = %d, want 404", p, r.Code)
			}
		}
	}
	for _, p := range []string{"", "/policy", "/budgets"} {
		if r := f.as(aliceTok, "GET", apiBase+"/keys/"+teamKey+p, nil); r.Code != 200 {
			t.Errorf("alice GET team key %s = %d", p, r.Code)
		}
	}
	// The page cursor is applied after filtering, so it cannot probe other ids.
	if r := f.as(aliceTok, "GET", apiBase+"/keys?after="+bobKey, nil); r.Code != 400 {
		t.Errorf("cursor on another's key = %d, want 400", r.Code)
	}

	if got := ids(t, f.as(aliceTok, "GET", apiBase+"/teams", nil)); !slices.Equal(got, []string{mine}) {
		t.Errorf("alice's teams = %v", got)
	}
	for _, p := range []string{"", "/members"} {
		if r := f.as(aliceTok, "GET", apiBase+"/teams/"+other+p, nil); r.Code != 404 {
			t.Errorf("alice GET other team %s = %d, want 404", p, r.Code)
		}
		if r := f.as(aliceTok, "GET", apiBase+"/teams/"+mine+p, nil); r.Code != 200 {
			t.Errorf("alice GET own team %s = %d", p, r.Code)
		}
	}

	// Leaving the team removes the team key at once, on the same session.
	f.must(f.do("DELETE", apiBase+"/teams/"+mine+"/members/"+alice, nil), 204)
	if r := f.as(aliceTok, "GET", apiBase+"/keys/"+teamKey, nil); r.Code != 404 {
		t.Errorf("team key after leaving = %d, want 404", r.Code)
	}
}

func TestPlaygroundByRole(t *testing.T) {
	p := newPgFx(t, pgOK)
	alice, aliceTok := p.addUser("alice@example.com", "member")
	_, viewerTok := p.addUser("viewer@example.com", "viewer")
	own := p.must(p.do("POST", apiBase+"/keys", keyBody("own", map[string]any{"user_id": alice})), 201)
	p.publish()

	run := func(tok, keyID, cfgID string) resp {
		return p.as(tok, "POST", apiBase+"/playground/run", runBody(keyID, cfgID, "pg/a", "hi"))
	}
	if r := run(aliceTok, own, ""); r.Code != 200 || !strings.Contains(string(r.Body), "gw.trace") {
		t.Errorf("member with own key = %d %s", r.Code, r.Body)
	}
	if r := run(aliceTok, p.keyID, ""); r.Code != 404 {
		t.Errorf("member spending the admin's key = %d, want 404", r.Code)
	}
	if r := run(aliceTok, "", p.cfgID); r.Code != 403 {
		t.Errorf("member running a config = %d, want 403", r.Code)
	}
	if r := run(viewerTok, own, ""); r.Code != 403 {
		t.Errorf("viewer running the playground = %d, want 403", r.Code)
	}
	if r := run(p.token, "", p.cfgID); r.Code != 200 {
		t.Errorf("admin running a config = %d %s", r.Code, r.Body)
	}
}
