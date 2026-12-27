package store

import (
	"context"
	"time"
)

// PrefixSkill starts a skill id.
const PrefixSkill = "skl"

// SkillStatus is the approval state of one version.
type SkillStatus string

// A version starts as a draft, is submitted, and is then approved or rejected.
// A rejected approval is how an approval is withdrawn.
const (
	SkillDraft    SkillStatus = "draft"
	SkillPending  SkillStatus = "pending"
	SkillApproved SkillStatus = "approved"
	SkillRejected SkillStatus = "rejected"
)

// Skill is a named folder of instructions (WI-67).
type Skill struct {
	ID, OrgID, Name, OwnerID string
	CreatedAt                time.Time
}

// SkillVersion is one immutable content of a skill. Files is the skill folder
// as JSON and is empty in listings.
type SkillVersion struct {
	SkillID      string
	Number       int
	AuthorID     string
	Description  string
	AllowedTools string // space separated, as SKILL.md states it
	Files        string
	Status       SkillStatus
	Note         string
	DecidedBy    string
	CreatedAt    time.Time
	DecidedAt    time.Time // zero until decided
}

// Skills keeps the skills library.
type Skills interface {
	CreateSkill(ctx context.Context, s Skill) (Skill, error)
	GetSkill(ctx context.Context, id string) (Skill, error)
	ListSkills(ctx context.Context, orgID string) ([]Skill, error)
	DeleteSkill(ctx context.Context, id string) error
	// CreateSkillVersion fails with ErrConflict when the number is taken.
	CreateSkillVersion(ctx context.Context, v SkillVersion) error
	GetSkillVersion(ctx context.Context, skillID string, number int) (SkillVersion, error)
	ListSkillVersions(ctx context.Context, skillID string) ([]SkillVersion, error)
	// ListOrgSkillVersions lists every version of an org's skills without files.
	ListOrgSkillVersions(ctx context.Context, orgID string) ([]SkillVersion, error)
	// SetSkillVersionStatus moves a version from one state to another and
	// reports whether it was in that state.
	SetSkillVersionStatus(ctx context.Context, v SkillVersion, from SkillStatus) (bool, error)
}
