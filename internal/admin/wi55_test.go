package admin_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

type budgetList struct {
	Data []struct {
		Period string  `json:"period"`
		Limit  float64 `json:"limit_usd"`
		Spent  float64 `json:"spent_usd"`
	} `json:"data"`
}

func TestOrgAndTeamBudgets(t *testing.T) {
	f := newFx(t)
	alice, aliceTok := f.addUser("alice@example.com", "member")
	mine := f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "mine"}), 201)
	other := f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "other"}), 201)
	f.must(f.do("POST", apiBase+"/teams/"+mine+"/members", map[string]any{"user_id": alice}), 201)

	for _, base := range []string{apiBase + "/org/budgets", apiBase + "/teams/" + mine + "/budgets"} {
		f.must(f.do("PUT", base+"/monthly", map[string]any{"limit_usd": 10}), 200)
		f.must(f.do("PUT", base+"/monthly", map[string]any{"limit_usd": 7}), 200)
		f.must(f.do("PUT", base+"/daily", map[string]any{"limit_usd": 1}), 200)
		var l budgetList
		f.do("GET", base, nil).JSON(t, &l)
		if len(l.Data) != 2 || l.Data[0].Period != "daily" || l.Data[1].Limit != 7 {
			t.Errorf("%s = %+v", base, l.Data)
		}
		for name, r := range map[string]resp{
			"bad period":  f.do("PUT", base+"/yearly", map[string]any{"limit_usd": 1}),
			"no amount":   f.do("PUT", base+"/total", map[string]any{}),
			"negative":    f.do("PUT", base+"/total", map[string]any{"limit_usd": -1}),
			"extra field": f.do("PUT", base+"/total", map[string]any{"limit_usd": 1, "spent_usd": 0}),
		} {
			if r.Code != 400 {
				t.Errorf("%s %s = %d %s, want 400", base, name, r.Code, r.Body)
			}
		}
		// Both are optional: the last one can go.
		f.must(f.do("DELETE", base+"/daily", nil), 204)
		f.must(f.do("DELETE", base+"/monthly", nil), 204)
		f.must(f.do("DELETE", base+"/monthly", nil), 404)
		f.must(f.do("DELETE", base+"/yearly", nil), 404)
	}

	f.must(f.do("PUT", apiBase+"/teams/"+mine+"/budgets/total", map[string]any{"limit_usd": 3}), 200)
	f.must(f.do("PUT", apiBase+"/teams/"+other+"/budgets/total", map[string]any{"limit_usd": 3}), 200)
	if r := f.as(aliceTok, "GET", apiBase+"/teams/"+mine+"/budgets", nil); r.Code != 200 {
		t.Errorf("member, own team = %d", r.Code)
	}
	if r := f.as(aliceTok, "GET", apiBase+"/teams/"+other+"/budgets", nil); r.Code != 404 {
		t.Errorf("member, other team = %d, want 404", r.Code)
	}
	if r := f.as(aliceTok, "PUT", apiBase+"/teams/"+mine+"/budgets/total", map[string]any{"limit_usd": 99}); r.Code != 403 {
		t.Errorf("member raising own team budget = %d, want 403", r.Code)
	}

	// A team of another org is not found.
	o := f.seedOtherOrg()
	theirs, err := f.st.CreateTeam(t.Context(), store.Team{OrgID: o.orgID, Slug: "theirs", Name: "theirs"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []resp{
		f.do("GET", apiBase+"/teams/"+theirs.ID+"/budgets", nil),
		f.do("PUT", apiBase+"/teams/"+theirs.ID+"/budgets/total", map[string]any{"limit_usd": 1}),
		f.do("DELETE", apiBase+"/teams/"+theirs.ID+"/budgets/total", nil),
	} {
		if r.Code != 404 {
			t.Errorf("other org team = %d %s, want 404", r.Code, r.Body)
		}
	}

	// Deleting a team takes its budgets with it.
	f.must(f.do("DELETE", apiBase+"/teams/"+mine, nil), 204)
	bs, err := f.st.ListBudgets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bs {
		if b.ScopeID == mine {
			t.Errorf("budget outlived its team: %+v", b)
		}
	}
}

func TestListKeysByTeam(t *testing.T) {
	f := newFx(t)
	_, aliceTok := f.addUser("alice@example.com", "member")
	team := f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "t"}), 201)
	a := f.must(f.do("POST", apiBase+"/keys", keyBody("a", map[string]any{"team_id": team})), 201)
	b := f.must(f.do("POST", apiBase+"/keys", keyBody("b", map[string]any{"team_id": team})), 201)
	f.mkKey("personal")
	path := apiBase + "/keys?team_id=" + team
	if got := ids(t, f.do("GET", path, nil)); !slices.Equal(got, sorted(a, b)) {
		t.Errorf("team keys = %v", got)
	}
	// The filter never shows a member a team they are not in.
	if got := ids(t, f.as(aliceTok, "GET", path, nil)); len(got) != 0 {
		t.Errorf("outsider sees %v", got)
	}
}

// Two keys of one team spend from the team's budget: once one key's calls have
// used it up, the other is refused too.
func TestTeamKeysShareTheTeamBudget(t *testing.T) {
	p := newPgFx(t, pgOK)
	team := p.must(p.do("POST", apiBase+"/teams", map[string]any{"slug": "squad"}), 201)
	alice, _ := p.addUser("alice@example.com", "member")
	p.must(p.do("POST", apiBase+"/teams/"+team+"/members", map[string]any{"user_id": alice}), 201)
	k1 := p.must(p.do("POST", apiBase+"/keys", keyBody("one", map[string]any{"team_id": team})), 201)
	k2 := p.must(p.do("POST", apiBase+"/keys", keyBody("two", map[string]any{"team_id": team})), 201)
	// 3 input and 2 output tokens at $1 and $2 per million cost $0.000007 a call.
	p.must(p.do("PUT", apiBase+"/teams/"+team+"/budgets/total", map[string]any{"limit_usd": 0.00001}), 200)
	p.publish()

	run := func(key string) resp { return p.do("POST", runPath, runBody(key, "", "pg/a", "hi")) }
	for i, key := range []string{k1, k2} {
		if r := run(key); r.Code != 200 || traceOf(t, string(r.Body)).Outcome != "ok" {
			t.Fatalf("call %d = %d %s", i, r.Code, r.Body)
		}
	}
	for _, key := range []string{k1, k2} {
		r := run(key)
		if r.Code != http.StatusTooManyRequests || r.Header.Get("x-gw-budget-exhausted") != "team" {
			t.Errorf("over the team budget = %d %v %s", r.Code, r.Header, r.Body)
		}
	}
	// A key outside the team is not affected.
	if r := run(p.keyID); r.Code != 200 || !strings.Contains(string(r.Body), "[DONE]") {
		t.Errorf("personal key = %d %s", r.Code, r.Body)
	}
}
