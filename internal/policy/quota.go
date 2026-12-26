package policy

import (
	"errors"
	"fmt"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// Sentinels for errors.Is on a *QuotaError.
var (
	ErrRateLimited     = errors.New("policy: rate limited")
	ErrBudgetExhausted = errors.New("policy: budget exhausted")
	// ErrUnpriced means a budget applies and a candidate target has no price,
	// so the request's cost cannot be bounded.
	ErrUnpriced = errors.New("policy: model has no price")
	// ErrLimitOutOfRange means n or the output limit is outside what Admit
	// accepts (MaxChoices, MaxOutputTokens).
	ErrLimitOutOfRange = errors.New("policy: n or output limit out of range")
)

// QuotaKind says which kind of limit refused a request.
type QuotaKind string

// Quota kinds.
const (
	QuotaRPM    QuotaKind = "rpm"
	QuotaTPM    QuotaKind = "tpm"
	QuotaBudget QuotaKind = "budget"
	// QuotaParallel is the cap on requests in flight.
	QuotaParallel QuotaKind = "parallel"
)

// QuotaError says which limit refused a request. It holds no money values and
// no body text.
type QuotaError struct {
	Kind       QuotaKind
	Scope      store.ScopeType // budget only: the first exhausted scope
	Period     store.Period    // budget only
	RetryAfter time.Duration   // rate limits only; 0 for budgets
	MaxOutput  int             // strict only: tokens the remaining budget could still pay for
	Strict     bool            // budget only: refused by strict mode's output floor
}

// Error implements error. It never contains an amount.
func (e *QuotaError) Error() string {
	if e.Kind == QuotaBudget {
		return fmt.Sprintf("policy: %s %s budget exhausted", e.Period, e.Scope)
	}
	return fmt.Sprintf("policy: %s limit exceeded", e.Kind)
}

// Is maps rpm and tpm to ErrRateLimited and budget to ErrBudgetExhausted.
func (e *QuotaError) Is(target error) bool {
	switch target {
	case ErrRateLimited:
		return e.Kind == QuotaRPM || e.Kind == QuotaTPM || e.Kind == QuotaParallel
	case ErrBudgetExhausted:
		return e.Kind == QuotaBudget
	}
	return false
}
