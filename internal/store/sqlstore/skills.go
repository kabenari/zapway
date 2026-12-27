package sqlstore

import (
	"context"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// Skills are not part of the config snapshot: no lock, no change signal.

func skillFrom(r sqlcgen.Skill) store.Skill {
	return store.Skill{ID: r.ID, OrgID: r.OrgID, Name: r.Name, OwnerID: r.OwnerID, CreatedAt: fromMS(r.CreatedAt)}
}

func skillVersionFrom(r sqlcgen.SkillVersion) store.SkillVersion {
	return store.SkillVersion{SkillID: r.SkillID, Number: int(r.Number), AuthorID: r.AuthorID, Description: r.Description,
		AllowedTools: r.AllowedTools, Files: r.Files, Status: store.SkillStatus(r.Status), Note: r.Note,
		DecidedBy: r.DecidedBy, CreatedAt: fromMS(r.CreatedAt), DecidedAt: fromMS(r.DecidedAt)}
}

// CreateSkill implements store.Skills.
func (s *Store) CreateSkill(ctx context.Context, k store.Skill) (store.Skill, error) {
	for field, v := range map[string]string{"org_id": k.OrgID, "name": k.Name, "owner_id": k.OwnerID} {
		if err := required(field, v); err != nil {
			return store.Skill{}, err
		}
	}
	k.ID, k.CreatedAt = idOr(k.ID, store.PrefixSkill), s.now()
	err := s.write(ctx, "create skill", false, func(q *sqlcgen.Queries) error {
		return q.CreateSkill(ctx, sqlcgen.CreateSkillParams{ID: k.ID, OrgID: k.OrgID, Name: k.Name, OwnerID: k.OwnerID, CreatedAt: k.CreatedAt.UnixMilli()})
	})
	if err != nil {
		return store.Skill{}, err
	}
	return k, nil
}

// GetSkill implements store.Skills.
func (s *Store) GetSkill(ctx context.Context, id string) (store.Skill, error) {
	row, err := s.r.GetSkill(ctx, id)
	return one(s.d, "get skill", row, err, skillFrom)
}

// ListSkills implements store.Skills.
func (s *Store) ListSkills(ctx context.Context, orgID string) ([]store.Skill, error) {
	rows, err := s.r.ListSkills(ctx, orgID)
	return many(s.d, "list skills", rows, err, skillFrom)
}

// DeleteSkill implements store.Skills.
func (s *Store) DeleteSkill(ctx context.Context, id string) error {
	n, err := s.jobRows(ctx, "delete skill", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteSkill(ctx, id) })
	if err == nil && n == 0 {
		return store.ErrNotFound
	}
	return err
}

// CreateSkillVersion implements store.Skills.
func (s *Store) CreateSkillVersion(ctx context.Context, v store.SkillVersion) error {
	return s.write(ctx, "create skill version", false, func(q *sqlcgen.Queries) error {
		return q.CreateSkillVersion(ctx, sqlcgen.CreateSkillVersionParams{SkillID: v.SkillID, Number: int64(v.Number),
			AuthorID: v.AuthorID, Description: v.Description, AllowedTools: v.AllowedTools, Files: v.Files,
			Status: string(v.Status), CreatedAt: tsOr(v.CreatedAt, s.now())})
	})
}

// GetSkillVersion implements store.Skills.
func (s *Store) GetSkillVersion(ctx context.Context, skillID string, number int) (store.SkillVersion, error) {
	row, err := s.r.GetSkillVersion(ctx, sqlcgen.GetSkillVersionParams{SkillID: skillID, Number: int64(number)})
	return one(s.d, "get skill version", row, err, skillVersionFrom)
}

// ListSkillVersions implements store.Skills.
func (s *Store) ListSkillVersions(ctx context.Context, skillID string) ([]store.SkillVersion, error) {
	rows, err := s.r.ListSkillVersions(ctx, skillID)
	return many(s.d, "list skill versions", rows, err, skillVersionFrom)
}

// ListOrgSkillVersions implements store.Skills.
func (s *Store) ListOrgSkillVersions(ctx context.Context, orgID string) ([]store.SkillVersion, error) {
	rows, err := s.r.ListOrgSkillVersions(ctx, orgID)
	return many(s.d, "list org skill versions", rows, err, func(r sqlcgen.ListOrgSkillVersionsRow) store.SkillVersion {
		return store.SkillVersion{SkillID: r.SkillID, Number: int(r.Number), AuthorID: r.AuthorID,
			Description: r.Description, Status: store.SkillStatus(r.Status)}
	})
}

// SetSkillVersionStatus implements store.Skills.
func (s *Store) SetSkillVersionStatus(ctx context.Context, v store.SkillVersion, from store.SkillStatus) (bool, error) {
	n, err := s.jobRows(ctx, "set skill version status", func(q *sqlcgen.Queries) (int64, error) {
		return q.SetSkillVersionStatus(ctx, sqlcgen.SetSkillVersionStatusParams{NewStatus: string(v.Status), Note: v.Note,
			DecidedBy: v.DecidedBy, DecidedAt: toMS(v.DecidedAt), SkillID: v.SkillID, Number: int64(v.Number), OldStatus: string(from)})
	})
	return n == 1, err
}
