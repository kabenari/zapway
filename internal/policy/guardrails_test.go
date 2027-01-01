package policy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/store"
)

func (f *fixture) guardrail(t testing.TB, name, rules string, on bool, targets ...store.GuardrailTarget) string {
	t.Helper()
	g, err := f.st.CreateGuardrail(t.Context(), store.Guardrail{OrgID: f.orgID, Name: name, Template: "custom",
		Rules: json.RawMessage(rules), Enabled: on})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetGuardrailTargets(t.Context(), g.ID, targets); err != nil {
		t.Fatal(err)
	}
	return g.ID
}

const blockWord = `[{"type":"blocked_words","words":["zebra"],"action":"block"}]`

// said reports whether a request saying zebra is blocked, and by which rules.
func said(t *testing.T, eff *Effective) []string {
	t.Helper()
	_, rep, err := eff.Guardrails().Input(canonical.SurfaceChatCompletions, []byte(`{"messages":[{"role":"user","content":"zebra"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, h := range rep.Hits {
		ids = append(ids, h.Rule)
	}
	return ids
}

func TestNamedGuardrailsByScope(t *testing.T) {
	f := newFixture(t)
	org := f.guardrail(t, "org", blockWord, true, store.GuardrailTarget{Scope: store.GuardrailOrg, ScopeID: f.orgID})
	team := f.guardrail(t, "team", blockWord, true,
		store.GuardrailTarget{Scope: store.GuardrailTeam, ScopeID: f.teamID},
		store.GuardrailTarget{Scope: store.GuardrailKey, ScopeID: f.teamKeyID})
	f.guardrail(t, "off", blockWord, false, store.GuardrailTarget{Scope: store.GuardrailOrg, ScopeID: f.orgID})
	f.setPolicy(t, store.ScopeKey, f.teamKeyID, `{"guardrails":`+blockWord+`}`)
	snap := f.build(t)
	e := NewEngine()
	want := map[string][]string{
		// Policy rules first, then each named guardrail once.
		f.teamKeyHash:   {"key/blocked_words#0", "guardrail/" + min(org, team) + "#0", "guardrail/" + max(org, team) + "#0"},
		f.noTeamKeyHash: {"guardrail/" + org + "#0"},
		f.otherTeamHash: {"guardrail/" + org + "#0"},
	}
	for hash, ids := range want {
		for _, resolve := range []func() (*Effective, error){
			func() (*Effective, error) { return e.Resolve(snap, key(t, snap, hash)) },
			// The playground's keys are built per request.
			func() (*Effective, error) { return e.ResolveUncached(snap, key(t, snap, hash)) },
		} {
			eff, err := resolve()
			if err != nil {
				t.Fatal(err)
			}
			if got := said(t, eff); strings.Join(got, " ") != strings.Join(ids, " ") {
				t.Errorf("rules = %v, want %v", got, ids)
			}
		}
	}

	// A key of another org is not reached by this org's targets.
	other := *key(t, snap, f.noTeamKeyHash)
	other.OrgID = "org_other"
	if got := snap.KeyGuardrails(&other); len(got) != 0 {
		t.Errorf("another org's key reached by %v", got)
	}
}

// A stored rule list that cannot be read refuses the key, as a bad policy does.
func TestNamedGuardrailUnreadableFailsClosed(t *testing.T) {
	f := newFixture(t)
	f.guardrail(t, "bad", `[{"type":"later","action":"block"}]`, true, store.GuardrailTarget{Scope: store.GuardrailKey, ScopeID: f.noTeamKeyID})
	snap := f.build(t)
	e := NewEngine()
	var bad *guardrails.Error
	if _, err := e.Resolve(snap, key(t, snap, f.noTeamKeyHash)); !errors.Is(err, ErrInvalidPolicy) || !errors.As(err, &bad) {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.Resolve(snap, key(t, snap, f.teamKeyHash)); err != nil {
		t.Fatalf("another key: %v", err)
	}
}

// With no guardrail reaching a key, checking a request costs no allocation,
// whether or not others are set up.
func TestNoGuardrailsAddNoWork(t *testing.T) {
	f := newFixture(t)
	f.guardrail(t, "off", blockWord, false, store.GuardrailTarget{Scope: store.GuardrailOrg, ScopeID: f.orgID})
	f.guardrail(t, "elsewhere", blockWord, true, store.GuardrailTarget{Scope: store.GuardrailKey, ScopeID: f.teamKeyID})
	snap := f.build(t)
	e := NewEngine()
	k := key(t, snap, f.noTeamKeyHash)
	body := []byte(`{"messages":[{"role":"user","content":"zebra"}]}`)
	allocs := testing.AllocsPerRun(100, func() {
		eff, err := e.Resolve(snap, k)
		if err != nil || eff.Guardrails() != nil || eff.RunChecks() != nil {
			t.Fatal("unexpected rules", err)
		}
		if _, _, err := eff.Guardrails().Input(canonical.SurfaceChatCompletions, body); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Errorf("allocations = %v, want 0", allocs)
	}
}

// BenchmarkGuardNoneSet is what a request with no guardrails pays.
func BenchmarkGuardNoneSet(b *testing.B) {
	f := newFixture(b)
	snap := f.build(b)
	e := NewEngine()
	k := key(b, snap, f.noTeamKeyHash)
	body := []byte(`{"messages":[{"role":"user","content":"zebra"}]}`)
	b.ReportAllocs()
	for b.Loop() {
		eff, err := e.Resolve(snap, k)
		if err != nil {
			b.Fatal(err)
		}
		if _, _, err := eff.Guardrails().Input(canonical.SurfaceChatCompletions, body); err != nil {
			b.Fatal(err)
		}
	}
}
