package snapshot

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/store"
)

// Guardrail is a named guardrail that is switched on. Rules is a list as in a
// policy body; callers must not mutate it.
type Guardrail struct {
	ID, OrgID string
	Rules     json.RawMessage
}

// attachGuardrails indexes the switched-on guardrails by what they are aimed at.
func (s *Snapshot) attachGuardrails(guardrails []store.Guardrail, targets []store.GuardrailTarget) {
	on := map[string]*Guardrail{}
	for _, g := range guardrails {
		if g.Enabled {
			on[g.ID] = &Guardrail{ID: g.ID, OrgID: g.OrgID, Rules: g.Rules}
		}
	}
	s.guardrails = map[guardrailTarget][]*Guardrail{}
	for _, t := range targets {
		if g := on[t.GuardrailID]; g != nil {
			k := guardrailTarget{t.Scope, t.ScopeID}
			s.guardrails[k] = append(s.guardrails[k], g)
		}
	}
}

type guardrailTarget struct {
	scope store.GuardrailScope
	id    string
}

// KeyGuardrails returns the guardrails of k's org that are aimed at the org,
// k's limit policy, its team or k itself, each once, ordered by id.
func (s *Snapshot) KeyGuardrails(k *Key) []*Guardrail {
	if len(s.guardrails) == 0 {
		return nil
	}
	var out []*Guardrail
	for _, t := range [...]guardrailTarget{{store.GuardrailOrg, k.OrgID}, {store.GuardrailPolicy, k.PolicyID},
		{store.GuardrailTeam, k.TeamID}, {store.GuardrailKey, k.ID}} {
		if t.id == "" {
			continue
		}
		for _, g := range s.guardrails[t] {
			if g.OrgID == k.OrgID {
				out = append(out, g)
			}
		}
	}
	slices.SortFunc(out, func(a, b *Guardrail) int { return strings.Compare(a.ID, b.ID) })
	return slices.Compact(out)
}
