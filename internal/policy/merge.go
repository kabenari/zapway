package policy

import (
	"slices"

	"github.com/zapway/zapway/internal/store"
)

// ScopedBody is a parsed policy tagged with the scope it came from.
type ScopedBody struct {
	Scope store.ScopeType
	ID    string
	Body  Body
}

// Effective is the merged, immutable policy for one key. It is safe for
// concurrent use. Callers must not mutate returned slices.
type Effective struct {
	allow      []string
	restricted bool
	allowFrom  store.ScopeType
	deny       []string
	required   []string

	rpm, tpm    int64 // 0 = unlimited
	enforcement Enforcement
	reservation int // 0 = unset, use DefaultOutputReservation

	tracing, zeroRetention bool
}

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
// Effective policy. It does no I/O and never fails: bodies are already parsed.
// With no bodies it returns the open policy: everything allowed, nothing
// required.
func Merge(bodies ...ScopedBody) *Effective {
	e := &Effective{}
	for _, sb := range bodies {
		if sb.Body.Allow != nil {
			e.allow = slices.Clone(sb.Body.Allow)
			e.restricted = true
			e.allowFrom = sb.Scope
		}
		if rl := sb.Body.RateLimits; rl != nil {
			if rl.RPM != nil {
				e.rpm = *rl.RPM
			}
			if rl.TPM != nil {
				e.tpm = *rl.TPM
			}
		}
		if sb.Body.BudgetEnforcement != "" {
			e.enforcement = Enforcement(sb.Body.BudgetEnforcement)
		}
		if sb.Body.DefaultOutputReservation != nil {
			e.reservation = *sb.Body.DefaultOutputReservation
		}
		if sb.Body.Tracing != nil {
			e.tracing = *sb.Body.Tracing
		}
		if sb.Body.ZeroRetention != nil && *sb.Body.ZeroRetention {
			e.zeroRetention = true
		}
		e.deny = append(e.deny, sb.Body.Deny...)
		e.required = append(e.required, sb.Body.RequiredMetadata...)
	}
	e.deny = sortedUnique(e.deny)
	e.required = sortedUnique(e.required)
	return e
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
func (e *Effective) Restricted() bool { return e.restricted }

// AllowSource reports the scope whose allow list won; ok is false when the
// policy is unrestricted.
func (e *Effective) AllowSource() (scope store.ScopeType, ok bool) {
	return e.allowFrom, e.restricted
}

// Allow returns the winning allow list, or nil when unrestricted. A restricted
// policy with an empty list returns a non-nil empty slice.
func (e *Effective) Allow() []string {
	if !e.restricted {
		return nil
	}
	if e.allow == nil {
		return []string{}
	}
	return e.allow
}

// Deny returns the de-duplicated, sorted union of every scope's deny list.
func (e *Effective) Deny() []string { return e.deny }

// RequiredMetadata returns the de-duplicated, sorted union of every scope's
// required metadata keys.
func (e *Effective) RequiredMetadata() []string { return e.required }

// RPM is the per-key requests-per-minute limit; 0 means unlimited.
func (e *Effective) RPM() int64 { return e.rpm }

// TPM is the per-key tokens-per-minute limit; 0 means unlimited.
func (e *Effective) TPM() int64 { return e.tpm }

// Enforcement is the budget enforcement mode; soft unless a scope says strict.
func (e *Effective) Enforcement() Enforcement {
	if e.enforcement == "" {
		return EnforceSoft
	}
	return e.enforcement
}

// DefaultOutputReservation is the output tokens reserved when the request sets
// no limit (D3); 4096 unless a scope says otherwise.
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
