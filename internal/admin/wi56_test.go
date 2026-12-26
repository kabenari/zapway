package admin_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// account creates a team and a service account in it.
func (f *fx) account(team, name string) (teamID, id string) {
	f.t.Helper()
	teamID = f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": team}), 201)
	id = f.must(f.do("POST", apiBase+"/service-accounts", map[string]any{"team_id": teamID, "name": name}), 201)
	return teamID, id
}

func saKey(name, account string) map[string]any {
	return keyBody(name, map[string]any{"service_account_id": account})
}

func TestServiceAccountCannotSignIn(t *testing.T) {
	f := newFx(t)
	_, id := f.account("ops", "bot@example.com")
	var key struct {
		Key string `json:"key"`
	}
	r := f.do("POST", apiBase+"/keys", saKey("k", id))
	f.must(r, 201)
	r.JSON(t, &key)

	for _, email := range []string{"bot@example.com", id} {
		if r := f.signIn(email, userPassword); r.Code != http.StatusUnauthorized {
			t.Errorf("login as %q = %d, want 401", email, r.Code)
		}
	}
	// Neither its key nor its id is an admin session.
	for _, token := range []string{key.Key, id} {
		if r := f.as(token, "GET", apiBase+"/auth/me", nil); r.Code != http.StatusUnauthorized {
			t.Errorf("admin API with %q = %d, want 401", token[:3], r.Code)
		}
	}
	// It is not a user, so it can be given no password or role.
	if r := f.do("PATCH", apiBase+"/users/"+id, map[string]any{"password": userPassword, "role": "admin"}); r.Code != http.StatusNotFound {
		t.Errorf("patch as a user = %d, want 404", r.Code)
	}
}

func TestServiceAccountKeysOutliveTheirCreator(t *testing.T) {
	p := newPgFx(t, pgOK)
	bob, bobTok := p.addUser("bob@example.com", "admin")
	team := p.must(p.do("POST", apiBase+"/teams", map[string]any{"slug": "squad"}), 201)
	sa := p.must(p.as(bobTok, "POST", apiBase+"/service-accounts", map[string]any{"team_id": team, "name": "ci"}), 201)
	k1 := p.must(p.as(bobTok, "POST", apiBase+"/keys", saKey("one", sa)), 201)
	k2 := p.must(p.as(bobTok, "POST", apiBase+"/keys", saKey("two", sa)), 201)
	p.must(p.do("PATCH", apiBase+"/users/"+bob, map[string]any{"disabled": true}), 200)
	p.publish()

	run := func(key string) resp { return p.do("POST", runPath, runBody(key, "", "pg/a", "hi")) }
	for _, key := range []string{k1, k2} {
		if r := run(key); r.Code != 200 || traceOf(t, string(r.Body)).Outcome != "ok" {
			t.Fatalf("after the creator was disabled = %d %s", r.Code, r.Body)
		}
	}

	p.must(p.do("PATCH", apiBase+"/service-accounts/"+sa, map[string]any{"disabled": true}), 200)
	p.publish()
	for _, key := range []string{k1, k2} {
		if r := run(key); r.Code != http.StatusConflict || r.errCode(t) != "key_inactive" {
			t.Errorf("disabled account = %d %s", r.Code, r.Body)
		}
	}
	if r := run(p.keyID); r.Code != 200 {
		t.Errorf("another key = %d %s", r.Code, r.Body)
	}

	p.must(p.do("PATCH", apiBase+"/service-accounts/"+sa, map[string]any{"disabled": false}), 200)
	p.publish()
	if r := run(k1); r.Code != 200 {
		t.Errorf("re-enabled account = %d %s", r.Code, r.Body)
	}
}

// The account's budget is shared by all its keys and only by them.
func TestServiceAccountBudget(t *testing.T) {
	p := newPgFx(t, pgOK)
	_, sa := p.account("squad", "ci")
	k1 := p.must(p.do("POST", apiBase+"/keys", saKey("one", sa)), 201)
	k2 := p.must(p.do("POST", apiBase+"/keys", saKey("two", sa)), 201)
	p.must(p.do("PUT", apiBase+"/service-accounts/"+sa+"/budgets/total", map[string]any{"limit_usd": 0.00001}), 200)
	p.publish()

	run := func(key string) resp { return p.do("POST", runPath, runBody(key, "", "pg/a", "hi")) }
	for i, key := range []string{k1, k2} {
		if r := run(key); r.Code != 200 || traceOf(t, string(r.Body)).Outcome != "ok" {
			t.Fatalf("call %d = %d %s", i, r.Code, r.Body)
		}
	}
	for _, key := range []string{k1, k2} {
		if r := run(key); r.Code != http.StatusTooManyRequests || r.Header.Get("x-gw-budget-exhausted") != "service_account" {
			t.Errorf("over the account budget = %d %v %s", r.Code, r.Header, r.Body)
		}
	}
	if r := run(p.keyID); r.Code != 200 {
		t.Errorf("personal key = %d %s", r.Code, r.Body)
	}
	if r := p.do("GET", apiBase+"/analytics/budgets", nil); !strings.Contains(string(r.Body), `"label":"ci"`) {
		t.Errorf("budget status = %s", r.Body)
	}
}

func TestAnalyticsByServiceAccount(t *testing.T) {
	f := newFx(t)
	team, sa := f.account("squad", "nightly-bot")
	at := f.clock.Now().Add(-time.Hour)
	row := func(user string, n int64) store.UsageRollup {
		return store.UsageRollup{Granularity: store.GranularityMinute, BucketStart: at, UserID: user, TeamID: team,
			Provider: "p", Model: "m", Status: 200, Requests: n, CostNanoUSD: n}
	}
	if err := f.st.UpsertUsageRollups(t.Context(), []store.UsageRollup{row(sa, 3), row(f.adminID, 2)}); err != nil {
		t.Fatal(err)
	}
	labels := func(query string) []string {
		var rep struct {
			Groups []struct {
				Dimensions []struct{ Label string }
				Stats      struct{ Requests int64 }
			}
		}
		r := f.do("GET", apiBase+"/analytics/usage?"+query, nil)
		if r.Code != 200 {
			t.Fatalf("%s = %d %s", query, r.Code, r.Body)
		}
		r.JSON(t, &rep)
		var out []string
		for _, g := range rep.Groups {
			out = append(out, g.Dimensions[0].Label+":"+strings.Repeat("x", int(g.Stats.Requests)))
		}
		return out
	}
	if got := labels("group_by=service_account"); !slices.Equal(got, []string{"nightly-bot:xxx", "(none):xx"}) {
		t.Errorf("by service account = %v", got)
	}
	// An account never shows up as a user.
	if got := labels("group_by=user"); !slices.Equal(got, []string{"(none):xxx", adminEmail + ":xx"}) {
		t.Errorf("by user = %v", got)
	}
	if got := labels("group_by=team&filter=service_account:" + sa); !slices.Equal(got, []string{"squad:xxx"}) {
		t.Errorf("filtered = %v", got)
	}
}

func TestServiceAccountAPI(t *testing.T) {
	f := newFx(t)
	alice, aliceTok := f.addUser("alice@example.com", "member")
	mine, sa := f.account("mine", "a")
	other, theirs := f.account("other", "b")
	f.must(f.do("POST", apiBase+"/teams/"+mine+"/members", map[string]any{"user_id": alice}), 201)
	base := apiBase + "/service-accounts"

	f.must(f.do("POST", base, map[string]any{"team_id": mine, "name": "a"}), 409)
	f.must(f.do("POST", base, map[string]any{"team_id": "team_nope", "name": "c"}), 400)
	f.must(f.do("POST", base, map[string]any{"name": "c"}), 400)
	f.must(f.do("PATCH", base+"/"+sa, map[string]any{"team_id": other}), 400)
	key := f.must(f.do("POST", apiBase+"/keys", saKey("k", sa)), 201)
	for name, body := range map[string]map[string]any{
		"with team": keyBody("x", map[string]any{"service_account_id": sa, "team_id": mine}),
		"with user": keyBody("x", map[string]any{"service_account_id": sa, "user_id": alice}),
		"unknown":   saKey("x", "sa_nope"),
	} {
		if r := f.do("POST", apiBase+"/keys", body); r.Code != 400 {
			t.Errorf("key %s = %d %s", name, r.Code, r.Body)
		}
	}
	f.must(f.do("PATCH", apiBase+"/keys/"+key, map[string]any{"user_id": alice}), 400)
	f.must(f.do("PATCH", apiBase+"/keys/"+key, map[string]any{"team_id": other}), 400)

	if got := ids(t, f.do("GET", apiBase+"/keys?service_account_id="+sa, nil)); !slices.Equal(got, []string{key}) {
		t.Errorf("account keys = %v", got)
	}
	if got := ids(t, f.as(aliceTok, "GET", base, nil)); !slices.Equal(got, []string{sa}) {
		t.Errorf("member sees %v", got)
	}
	if got := ids(t, f.as(aliceTok, "GET", base+"?team_id="+other, nil)); len(got) != 0 {
		t.Errorf("member sees other team's %v", got)
	}
	for _, path := range []string{"", "/policy", "/budgets"} {
		if r := f.as(aliceTok, "GET", base+"/"+theirs+path, nil); r.Code != 404 {
			t.Errorf("member, other team %q = %d, want 404", path, r.Code)
		}
	}
	f.must(f.do("PUT", base+"/"+sa+"/policy", map[string]any{"allow": []string{"pg/*"}}), 200)
	f.must(f.do("PUT", base+"/"+sa+"/policy", map[string]any{"unlimited_budget": true}), 400)

	// Another organisation's account is not found, and cannot own a key.
	o := f.seedOtherOrg()
	team, err := f.st.CreateTeam(t.Context(), store.Team{OrgID: o.orgID, Slug: "far", Name: "far"})
	if err != nil {
		t.Fatal(err)
	}
	far, err := f.st.CreateServiceAccount(t.Context(), store.ServiceAccount{OrgID: o.orgID, TeamID: team.ID, Name: "far"})
	if err != nil {
		t.Fatal(err)
	}
	f.must(f.do("GET", base+"/"+far.ID, nil), 404)
	f.must(f.do("PATCH", base+"/"+far.ID, map[string]any{"disabled": true}), 404)
	f.must(f.do("DELETE", base+"/"+far.ID, nil), 404)
	f.must(f.do("POST", apiBase+"/keys", saKey("x", far.ID)), 400)

	// Neither the account nor its team can go while keys remain.
	f.must(f.do("DELETE", base+"/"+sa, nil), 409)
	f.must(f.do("DELETE", apiBase+"/teams/"+mine, nil), 409)
	f.must(f.do("DELETE", apiBase+"/keys/"+key, nil), 204)
	f.must(f.do("DELETE", base+"/"+sa, nil), 204)
	f.must(f.do("DELETE", apiBase+"/teams/"+mine, nil), 204)
}

// An admin changing their own password goes through /auth/password, which asks
// for the current one.
func TestOwnPasswordNeedsTheCurrentOne(t *testing.T) {
	f := newFx(t)
	tok := f.newSession(f.adminID)
	r := f.as(tok, "PATCH", apiBase+"/users/"+f.adminID, map[string]any{"password": userPassword})
	if r.Code != http.StatusForbidden {
		t.Fatalf("own password by PATCH = %d %s, want 403", r.Code, r.Body)
	}
	if r := f.signIn(adminEmail, userPassword); r.Code != http.StatusUnauthorized {
		t.Errorf("the refused password works: %d", r.Code)
	}
	f.must(f.as(tok, "PATCH", apiBase+"/users/"+f.adminID, map[string]any{"name": "renamed"}), 200)
}
