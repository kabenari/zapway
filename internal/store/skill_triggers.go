package store

import (
	"context"
	"time"
)

// PrefixSkillTrigger starts a skill trigger id.
const PrefixSkillTrigger = "strg"

// Trigger kinds.
const (
	TriggerCalls    = "calls"
	TriggerSchedule = "schedule"
	TriggerFinding  = "finding"
)

// SkillTrigger says when a skill runs by itself, paid by a key (WI-70). Input
// is ciphertext. Pending counts calls not yet answered by a run.
type SkillTrigger struct {
	ID, OrgID, SkillID, KeyID, Model string
	Kind                             string
	EveryCalls, EveryMinutes         int
	Finding, Input                   string
	MaxCostNano                      int64
	MinGapMinutes                    int
	Notify, OrgWide                  bool
	CreatedBy                        string
	Pending                          int64
	NextAt, LastRunAt                time.Time
	LastRunID, Seen, Note            string
	Revision                         int
	CreatedAt                        time.Time
}

// SkillTriggers keeps them. Writes emit no change signal.
type SkillTriggers interface {
	// CreateSkillTrigger fails with ErrConflict when the skill already has one
	// on the key.
	CreateSkillTrigger(ctx context.Context, t SkillTrigger) (SkillTrigger, error)
	GetSkillTrigger(ctx context.Context, id string) (SkillTrigger, error)
	ListSkillTriggers(ctx context.Context) ([]SkillTrigger, error)
	DeleteSkillTrigger(ctx context.Context, id string) error
	// AddSkillTriggerCalls counts calls on the key's call triggers, keeping at
	// most ten runs' worth.
	AddSkillTriggerCalls(ctx context.Context, keyID string, calls int64) error
	// ClaimSkillTrigger takes used calls off and writes t's NextAt, LastRunAt
	// and Seen, if the trigger is still at t.Revision. It reports whether this
	// call did.
	ClaimSkillTrigger(ctx context.Context, t SkillTrigger, used int64) (bool, error)
	// NoteSkillTrigger records the last run, or why there was none.
	NoteSkillTrigger(ctx context.Context, id, note, lastRunID string) error
	SetSkillTriggerInput(ctx context.Context, id, input string) error
	CountUnfinishedSkillRunsFor(ctx context.Context, skillID, keyID string) (int, error)
}
