package store

import (
	"context"
	"encoding/json"
	"time"
)

// PrefixGuardrail starts a guardrail id.
const PrefixGuardrail = "grl"

// Guardrail is a named set of content rules that an admin switches on and aims
// at an org, limit policy, team or key. Rules is a list as in a policy body.
type Guardrail struct {
	ID, OrgID, Name string
	Template        string
	Rules           json.RawMessage
	Enabled         bool
	// Check is the configuration of an outside check (WI-79), nil for a
	// guardrail with rules. Secret is its sealed secrets, "" for none.
	Check                json.RawMessage
	Secret               string
	CreatedAt, UpdatedAt time.Time
}

// GuardrailScope says what kind of thing a guardrail is aimed at.
type GuardrailScope string

// Guardrail scopes, highest first.
const (
	GuardrailOrg    GuardrailScope = "org"
	GuardrailPolicy GuardrailScope = "policy"
	GuardrailTeam   GuardrailScope = "team"
	GuardrailKey    GuardrailScope = "key"
)

// GuardrailTarget aims one guardrail at one org, limit policy, team or key.
type GuardrailTarget struct {
	GuardrailID string
	Scope       GuardrailScope
	ScopeID     string
}

// GuardrailHit counts the requests of one hour in which a guardrail matched. It
// has no field that can hold text.
type GuardrailHit struct {
	GuardrailID string
	Hour        time.Time
	Direction   string // "input" or "output"
	Verdict     string // "blocked", "redacted" or "audit"
	Requests    int64
}

// Guardrails keeps the named guardrails, their targets and their hit counts.
// The targets of a deleted key, team or limit policy go with it.
type Guardrails interface {
	CreateGuardrail(ctx context.Context, g Guardrail) (Guardrail, error)
	GetGuardrail(ctx context.Context, id string) (Guardrail, error)
	// ListGuardrails lists every org's guardrails, oldest first.
	ListGuardrails(ctx context.Context) ([]Guardrail, error)
	// UpdateGuardrail rewrites the name, rules, check, secret and enabled flag.
	UpdateGuardrail(ctx context.Context, g Guardrail) (Guardrail, error)
	// DeleteGuardrail also deletes its targets and counts.
	DeleteGuardrail(ctx context.Context, id string) error
	ListGuardrailTargets(ctx context.Context) ([]GuardrailTarget, error)
	// SetGuardrailTargets replaces a guardrail's targets.
	SetGuardrailTargets(ctx context.Context, id string, targets []GuardrailTarget) error

	// AddGuardrailHits adds to the hourly counts, all or nothing. It emits no
	// change signal.
	AddGuardrailHits(ctx context.Context, hits []GuardrailHit) error
	// ListGuardrailHits returns one guardrail's counts from since on, by hour.
	ListGuardrailHits(ctx context.Context, id string, since time.Time) ([]GuardrailHit, error)
	// SumGuardrailHits totals the counts from since on for each of an org's
	// guardrails that has any.
	SumGuardrailHits(ctx context.Context, orgID string, since time.Time) (map[string]int64, error)
	DeleteGuardrailHitsBefore(ctx context.Context, t time.Time) error
}
