package store

import (
	"context"
	"encoding/json"
	"time"
)

// Id prefixes of WI-65 rows.
const (
	PrefixLimitPolicy   = "lpol"
	PrefixPolicyRequest = "preq"
	PrefixRecentRequest = "rreq"
)

// BudgetMode says whether a limit policy's budget is per key or one pot.
type BudgetMode string

// Budget modes.
const (
	BudgetPerKey BudgetMode = "per_key"
	BudgetShared BudgetMode = "shared"
)

// LimitPolicy is a named set of limits assigned to keys. Its body is opaque
// here and owned by the admin plane, which writes it onto each key.
type LimitPolicy struct {
	ID         string
	OrgID      string
	Name       string
	BudgetMode BudgetMode
	Body       json.RawMessage
	// SharedBudgetID is the pot of a shared policy; nil for a per-key one.
	SharedBudgetID *string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Policy request states.
const (
	RequestPending  = "pending"
	RequestApproved = "approved"
	RequestRejected = "rejected"
)

// PolicyRequest is a key owner asking for a different limit policy.
type PolicyRequest struct {
	ID          string
	OrgID       string
	KeyID       string
	PolicyID    string
	RequestedBy string
	Reason      string
	Status      string
	DecidedBy   string
	Note        string
	CreatedAt   time.Time
	DecidedAt   time.Time // zero while pending
}

// LimitPolicies manages named limit policies and the requests to change them.
// The request path reads none of it.
type LimitPolicies interface {
	CreateLimitPolicy(ctx context.Context, p LimitPolicy) (LimitPolicy, error)
	GetLimitPolicy(ctx context.Context, id string) (LimitPolicy, error)
	ListLimitPolicies(ctx context.Context, orgID string) ([]LimitPolicy, error)
	UpdateLimitPolicy(ctx context.Context, p LimitPolicy) (LimitPolicy, error)
	// DeleteLimitPolicy fails with ErrReference while a key uses the policy.
	DeleteLimitPolicy(ctx context.Context, id string) error

	CreatePolicyRequest(ctx context.Context, r PolicyRequest) (PolicyRequest, error)
	GetPolicyRequest(ctx context.Context, id string) (PolicyRequest, error)
	// ListPolicyRequests returns the org's requests, oldest first.
	ListPolicyRequests(ctx context.Context, orgID string) ([]PolicyRequest, error)
	// DecidePolicyRequest sets status, decider, note and time of a pending
	// request. It returns ErrNotFound when the request is not pending.
	DecidePolicyRequest(ctx context.Context, r PolicyRequest) error
}

// RecentRequest is the metadata of one finished request. It has no field that
// can hold a prompt or a reply.
type RecentRequest struct {
	TraceID      string
	OrgID        string
	KeyID        string
	UserID       string
	TeamID       string
	TS           time.Time
	Provider     string
	Model        string
	Status       int
	Outcome      string
	ErrorKind    string
	Stream       bool
	InputTokens  int64
	OutputTokens int64
	CachedTokens int64
	CostNanoUSD  int64
	LatencyMs    int64
	Tags         map[string]string
	RouteReason  string // why a headroom config picked; "" otherwise
}

// RecentRequests keeps the newest requests of each key. Intended for async
// callers only; writes emit no change signal.
type RecentRequests interface {
	// SaveRecentRequests appends rows, then keeps only the newest keep rows of
	// each key it wrote to.
	SaveRecentRequests(ctx context.Context, rows []RecentRequest, keep int) error
	// ListRecentRequests returns up to limit rows of the org, newest first; a
	// non-empty keyID selects one key.
	ListRecentRequests(ctx context.Context, orgID, keyID string, limit int) ([]RecentRequest, error)
}
