package snapshot

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/store"
)

// Guardrail is a named guardrail that is switched on. It has Rules, a list as
// in a policy body, or a Check; callers must not mutate either.
type Guardrail struct {
	ID, OrgID string
	Rules     json.RawMessage
	// Check is set for an outside check (WI-79).
	Check *guardcheck.Spec
	// Invalid says the stored check cannot be read: requests of the keys it
	// reaches are refused, as with an unreadable policy.
	Invalid bool
}

// IssueGuardrailSecretUndecryptable means a check's secrets could not be opened;
// the check stays and always fails, so on_error decides.
const IssueGuardrailSecretUndecryptable IssueKind = "guardrail_secret_undecryptable"

// GuardrailSecretLabel binds a check's sealed secrets to its row, kind and
// destination, so they can never be sent anywhere else.
func GuardrailSecretLabel(id string, check guardcheck.Check) string {
	b, _ := json.Marshal(append([]string{id, check.Kind}, check.Destinations()...)) // strings always marshal
	return "guardrail:" + string(b)
}

// OpenGuardrailSecrets decrypts a check's sealed secrets; "" gives none.
func OpenGuardrailSecrets(dec Decrypter, id string, check guardcheck.Check, sealed string) (map[string]string, bool) {
	if sealed == "" {
		return nil, true
	}
	o, ok := dec.(sealedOpener)
	if !ok {
		return nil, false
	}
	plain, err := o.Open(sealed, GuardrailSecretLabel(id, check))
	var out map[string]string
	if err != nil || json.Unmarshal(plain, &out) != nil {
		return nil, false
	}
	return out, true
}

// checkSpec is the check of a stored guardrail.
func (s *Snapshot) checkSpec(g store.Guardrail, dec Decrypter) (*guardcheck.Spec, bool) {
	c, err := guardcheck.ParseCheck(g.Check)
	if err != nil {
		return nil, false
	}
	spec := &guardcheck.Spec{ID: g.ID, Name: g.Name, Updated: g.UpdatedAt, Check: c}
	secrets, ok := OpenGuardrailSecrets(dec, g.ID, c, g.Secret)
	if !ok {
		spec.Broken = guardcheck.FailSecret
		s.issues = append(s.issues, Issue{Kind: IssueGuardrailSecretUndecryptable, Resource: "guardrail", ID: g.ID, Detail: "secrets cannot be decrypted; the check always fails"})
	}
	spec.Secrets = secrets
	return spec, true
}

// attachGuardrails indexes the switched-on guardrails by what they are aimed at.
func (s *Snapshot) attachGuardrails(guardrails []store.Guardrail, targets []store.GuardrailTarget, dec Decrypter) {
	on := map[string]*Guardrail{}
	for _, g := range guardrails {
		if g.Enabled {
			sg := &Guardrail{ID: g.ID, OrgID: g.OrgID, Rules: g.Rules}
			if len(g.Check) > 0 {
				spec, ok := s.checkSpec(g, dec)
				sg.Check, sg.Invalid = spec, !ok
			}
			on[g.ID] = sg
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
