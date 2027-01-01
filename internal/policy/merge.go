package policy

import (
	"slices"

	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/store"
)

// ScopedBody is a parsed policy tagged with the scope it came from.
type ScopedBody struct {
	Scope store.ScopeType
	ID    string
	Body  Body
}

// AllowList is the allow list one scope set.
type AllowList struct {
	Scope    store.ScopeType
	Patterns []string // empty allows nothing
}

// Effective is the merged, immutable policy for one key. It is safe for
// concurrent use. Callers must not mutate returned slices.
type Effective struct {
	allows   []AllowList // a name must match every one
	deny     []string
	required []string
	complete bool // the key states every limit; set by the Engine

	rpm, tpm    int64 // 0 = unlimited
	enforcement Enforcement
	reservation int // 0 = unset, use DefaultOutputReservation

	tracing, zeroRetention bool
	skills                 *bool

	parallel    int64    // tightest positive value; 0 = none set
	anyParallel bool     // some scope said 0
	extraFields []string // the key's own, never widened by another scope

	guardrails *guardrails.Set // every scope's rules; nil when there are none

	// checks are every outside check that reaches the key; run are those its
	// requests go through, nil when there are none.
	checks []guardcheck.Spec
	run    *guardcheck.Checks
}

// addChecks splits the checks by direction. A key that keeps no data skips
// those that do not allow such keys.
func (e *Effective) addChecks(specs []guardcheck.Spec) {
	e.checks = specs
	var run guardcheck.Checks
	for _, s := range specs {
		if e.zeroRetention && !s.Check.AllowZeroRetention {
			continue
		}
		if s.Check.Input() {
			run.Input = append(run.Input, s)
		}
		if s.Check.Output() {
			run.Output = append(run.Output, s)
		}
	}
	if len(run.Input)+len(run.Output) > 0 {
		e.run = &run
	}
}

// Checks lists the outside checks that reach the key.
func (e *Effective) Checks() []guardcheck.Spec { return e.checks }

// RunChecks is the checks the key's requests go through, by direction; nil when
// there are none.
func (e *Effective) RunChecks() *guardcheck.Checks { return e.run }

// Enforcement is the budget enforcement mode.
type Enforcement string

// Budget enforcement modes (D3).
const (
	EnforceSoft   Enforcement = "soft"
	EnforceStrict Enforcement = "strict"
)

// Admission defaults and floors (D3).
const (
	DefaultOutputReservation = 4096 // tokens, when neither request nor policy says
	StrictMinOutput          = 256  // strict mode rejects when less output fits
)

// Merge combines bodies ordered least specific first (org, team, key) into an
// Effective policy. Limits combine to the strictest, so no scope can widen
// another. It does no I/O and never fails: bodies are already parsed. With no
// bodies it returns the open policy: everything allowed, nothing required.
func Merge(bodies ...ScopedBody) *Effective { return merge(nil, bodies) }

// merge is Merge with the rules of the named guardrails, which only add.
func merge(named []guardrails.Rule, bodies []ScopedBody) *Effective {
	e := &Effective{}
	var rules []guardrails.Rule
	for _, sb := range bodies {
		if sb.Body.Allow != nil {
			e.allows = append(e.allows, AllowList{Scope: sb.Scope, Patterns: slices.Clone(sb.Body.Allow)})
		}
		if rl := sb.Body.RateLimits; rl != nil {
			if rl.RPM != nil {
				e.rpm = tighter(e.rpm, *rl.RPM)
			}
			if rl.TPM != nil {
				e.tpm = tighter(e.tpm, *rl.TPM)
			}
			if rl.MaxParallel != nil {
				e.parallel = tighter(e.parallel, *rl.MaxParallel)
				e.anyParallel = e.anyParallel || *rl.MaxParallel == 0
			}
		}
		if m := Enforcement(sb.Body.BudgetEnforcement); m != "" && e.enforcement != EnforceStrict {
			e.enforcement = m
		}
		if sb.Body.DefaultOutputReservation != nil {
			e.reservation = max(e.reservation, *sb.Body.DefaultOutputReservation)
		}
		if sb.Body.Tracing != nil {
			e.tracing = *sb.Body.Tracing
		}
		if sb.Body.ZeroRetention != nil && *sb.Body.ZeroRetention {
			e.zeroRetention = true
		}
		if on := sb.Body.Skills; on != nil && (e.skills == nil || !*on) {
			e.skills = on
		}
		if sb.Scope == store.ScopeKey {
			e.extraFields = append(e.extraFields, sb.Body.ExtraFields...)
		}
		for _, r := range sb.Body.Guardrails {
			r.ID = string(sb.Scope) + "/" + r.ID
			rules = append(rules, r)
		}
		e.deny = append(e.deny, sb.Body.Deny...)
		e.required = append(e.required, sb.Body.RequiredMetadata...)
	}
	e.guardrails = guardrails.NewSet(append(rules, named...))
	e.deny = sortedUnique(e.deny)
	e.required = sortedUnique(e.required)
	return e
}

// tighter returns the stricter of two rate limits, where 0 is no limit.
func tighter(a, b int64) int64 {
	if a == 0 || b == 0 {
		return max(a, b)
	}
	return min(a, b)
}

func sortedUnique(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	s = slices.Clone(s)
	slices.Sort(s)
	return slices.Compact(s)
}

// Restricted reports whether some scope set an allow list.
func (e *Effective) Restricted() bool { return len(e.allows) > 0 }

// AllowLists returns the allow list of every scope that set one, least
// specific first; nil when unrestricted.
func (e *Effective) AllowLists() []AllowList { return e.allows }

// Complete reports whether the key states every limit: a key policy with
// allow, rate_limits.rpm and rate_limits.tpm, plus either a key budget or
// unlimited_budget. Only Engine sets it; the data plane refuses a key without.
func (e *Effective) Complete() bool { return e.complete }

// Deny returns the de-duplicated, sorted union of every scope's deny list.
func (e *Effective) Deny() []string { return e.deny }

// RequiredMetadata returns the de-duplicated, sorted union of every scope's
// required metadata keys.
func (e *Effective) RequiredMetadata() []string { return e.required }

// RPM is the per-key requests-per-minute limit; 0 means unlimited.
func (e *Effective) RPM() int64 { return e.rpm }

// TPM is the per-key tokens-per-minute limit; 0 means unlimited.
func (e *Effective) TPM() int64 { return e.tpm }

// DefaultMaxParallel is the per-key cap on requests in flight when no scope
// sets one.
const DefaultMaxParallel = 100

// MaxParallel is the per-key limit on requests in flight; 0 means unlimited.
func (e *Effective) MaxParallel() int64 {
	switch {
	case e.parallel > 0:
		return e.parallel
	case e.anyParallel:
		return 0
	}
	return DefaultMaxParallel
}

// AllowsField reports whether the key permits forwarding the named request
// field although the gateway does not know it.
func (e *Effective) AllowsField(name string) bool {
	return slices.Contains(e.extraFields, "*") || slices.Contains(e.extraFields, name)
}

// Guardrails is the content rules of every scope; nil when there are none.
func (e *Effective) Guardrails() *guardrails.Set { return e.guardrails }

// Enforcement is the budget enforcement mode; soft unless a scope says strict.
func (e *Effective) Enforcement() Enforcement {
	if e.enforcement == "" {
		return EnforceSoft
	}
	return e.enforcement
}

// DefaultOutputReservation is the output tokens reserved when the request sets
// no limit (D3): the largest value any scope set, else 4096.
func (e *Effective) DefaultOutputReservation() int {
	if e.reservation <= 0 {
		return DefaultOutputReservation
	}
	return e.reservation
}

// Tracing reports whether request and response bodies may be logged: the most
// specific scope's tracing value, and never under ZeroRetention.
func (e *Effective) Tracing() bool { return e.tracing && !e.zeroRetention }

// ZeroRetention reports whether any scope forbids keeping content.
func (e *Effective) ZeroRetention() bool { return e.zeroRetention }

// Skills reports whether skill runs are allowed: false if any scope refuses,
// true if some scope allows and none refuses, nil when no scope says.
func (e *Effective) Skills() *bool { return e.skills }
