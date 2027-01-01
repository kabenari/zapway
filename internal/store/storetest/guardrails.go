package storetest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func guardrailStore(t *testing.T, e *env) {
	b := e.base()
	key := e.key(b, "aa11")
	policy := must(e.s.CreateLimitPolicy(e.ctx, store.LimitPolicy{OrgID: b.org.ID, Name: "std", BudgetMode: store.BudgetPerKey}))
	changes := e.s.Changes(e.ctx)
	signalled := func() bool {
		select {
		case <-changes:
			return true
		default:
			return false
		}
	}

	rules := json.RawMessage(`[{"type":"secrets","action":"audit"}]`)
	g := must(e.s.CreateGuardrail(e.ctx, store.Guardrail{OrgID: b.org.ID, Name: "keys", Template: "secrets", Rules: rules}))
	eq(t, "starts off", g.Enabled, false)
	eq(t, "rules", string(g.Rules), string(rules))
	eq(t, "signalled", signalled(), true)
	g.Name, g.Enabled = "Keys", true
	g = must(e.s.UpdateGuardrail(e.ctx, g))
	eq(t, "name", must(e.s.GetGuardrail(e.ctx, g.ID)).Name, "Keys")
	eq(t, "on", must(e.s.ListGuardrails(e.ctx))[0].Enabled, true)
	eq(t, "no check", len(g.Check), 0)

	checked := must(e.s.CreateGuardrail(e.ctx, store.Guardrail{OrgID: b.org.ID, Name: "web", Template: "custom",
		Rules: json.RawMessage(`[]`), Check: json.RawMessage(`{"kind":"webhook"}`), Secret: "sealed"}))
	eq(t, "check", string(checked.Check), `{"kind":"webhook"}`)
	eq(t, "secret", checked.Secret, "sealed")
	checked.Check, checked.Secret = json.RawMessage(`{"kind":"judge"}`), "other"
	checked = must(e.s.UpdateGuardrail(e.ctx, checked))
	eq(t, "updated check", string(must(e.s.GetGuardrail(e.ctx, checked.ID)).Check), `{"kind":"judge"}`)
	eq(t, "updated secret", checked.Secret, "other")
	ok(e.s.DeleteGuardrail(e.ctx, checked.ID))
	signalled()

	targets := []store.GuardrailTarget{
		{GuardrailID: g.ID, Scope: store.GuardrailKey, ScopeID: key.ID},
		{GuardrailID: g.ID, Scope: store.GuardrailOrg, ScopeID: b.org.ID},
		{GuardrailID: g.ID, Scope: store.GuardrailPolicy, ScopeID: policy.ID},
		{GuardrailID: g.ID, Scope: store.GuardrailTeam, ScopeID: b.team.ID},
	}
	ok(e.s.SetGuardrailTargets(e.ctx, g.ID, targets))
	eq(t, "targets", len(must(e.s.ListGuardrailTargets(e.ctx))), 4)
	wantErr(t, e.s.SetGuardrailTargets(e.ctx, g.ID, []store.GuardrailTarget{{Scope: "user", ScopeID: "x"}}), store.ErrInvalid)
	eq(t, "kept after a refused change", len(must(e.s.ListGuardrailTargets(e.ctx))), 4)

	// Targets go with their owner.
	ok(e.s.DeleteVirtualKey(e.ctx, key.ID))
	ok(e.s.DeleteTeam(e.ctx, b.team.ID))
	ok(e.s.DeleteLimitPolicy(e.ctx, policy.ID))
	left := must(e.s.ListGuardrailTargets(e.ctx))
	eq(t, "targets left", len(left), 1)
	eq(t, "the org's", left[0].Scope, store.GuardrailOrg)

	signalled()
	hour := epoch.Truncate(time.Hour)
	hit := store.GuardrailHit{GuardrailID: g.ID, Hour: hour, Direction: "input", Verdict: "blocked", Requests: 2}
	old := hit
	old.Hour = hour.Add(-100 * 24 * time.Hour)
	ok(e.s.AddGuardrailHits(e.ctx, []store.GuardrailHit{hit, old}))
	ok(e.s.AddGuardrailHits(e.ctx, []store.GuardrailHit{hit}))
	eq(t, "counting signals nothing", signalled(), false)
	got := must(e.s.ListGuardrailHits(e.ctx, g.ID, hour))
	eq(t, "hours", len(got), 1)
	eq(t, "added up", got[0].Requests, 4)
	eq(t, "hour", got[0].Hour, hour)
	eq(t, "sum", must(e.s.SumGuardrailHits(e.ctx, b.org.ID, old.Hour))[g.ID], 6)
	eq(t, "another org", len(must(e.s.SumGuardrailHits(e.ctx, "org_other", old.Hour))), 0)
	ok(e.s.DeleteGuardrailHitsBefore(e.ctx, hour.Add(-90*24*time.Hour)))
	eq(t, "old removed", len(must(e.s.ListGuardrailHits(e.ctx, g.ID, time.Unix(0, 0)))), 1)

	// A failed transaction leaves nothing behind.
	_ = e.s.InTx(context.WithoutCancel(e.ctx), func(tx store.Store) error {
		_, _ = tx.CreateGuardrail(e.ctx, store.Guardrail{OrgID: b.org.ID, Name: "x", Template: "custom", Rules: rules})
		return store.ErrInvalid
	})
	eq(t, "rolled back", len(must(e.s.ListGuardrails(e.ctx))), 1)

	ok(e.s.DeleteGuardrail(e.ctx, g.ID))
	eq(t, "targets gone", len(must(e.s.ListGuardrailTargets(e.ctx))), 0)
	eq(t, "counts gone", len(must(e.s.ListGuardrailHits(e.ctx, g.ID, time.Unix(0, 0)))), 0)
	wantErr(t, e.s.DeleteGuardrail(e.ctx, g.ID), store.ErrNotFound)
	// A count that arrives late does not fail.
	ok(e.s.AddGuardrailHits(e.ctx, []store.GuardrailHit{hit}))
	wantErr(t, func() error { _, err := e.s.GetGuardrail(e.ctx, g.ID); return err }(), store.ErrNotFound)
}
