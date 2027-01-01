package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// scopeCleanup deletes the policy and budget rows of a deleted scope, and the
// guardrail targets naming it. The scope is polymorphic, so no foreign key does
// this.
func scopeCleanup(ctx context.Context, q *sqlcgen.Queries, scope store.ScopeType, id string) error {
	if err := q.DeletePoliciesForScope(ctx, sqlcgen.DeletePoliciesForScopeParams{ScopeType: string(scope), ScopeID: id}); err != nil {
		return err
	}
	if err := q.DeleteGuardrailTargetsForScope(ctx, sqlcgen.DeleteGuardrailTargetsForScopeParams{Scope: string(scope), ScopeID: id}); err != nil {
		return err
	}
	return q.DeleteBudgetsForScope(ctx, sqlcgen.DeleteBudgetsForScopeParams{ScopeType: string(scope), ScopeID: id})
}

// deleteScoped deletes a scope owner, then its policy and budget rows, in one
// transaction. The cleanup runs only when a row was deleted.
func (s *Store) deleteScoped(ctx context.Context, op string, scope store.ScopeType, id string, del func(q *sqlcgen.Queries) (int64, error)) error {
	return s.write(ctx, op, true, func(q *sqlcgen.Queries) error {
		n, err := del(q)
		if err != nil {
			return err
		}
		if n == 0 {
			return sql.ErrNoRows
		}
		return scopeCleanup(ctx, q, scope, id)
	})
}

// CreateOrg implements store.Orgs.
func (s *Store) CreateOrg(ctx context.Context, o store.Org) (store.Org, error) {
	if err := store.ValidateSlug(o.Slug); err != nil {
		return store.Org{}, fmt.Errorf("create org: %w", err)
	}
	if err := required("org name", o.Name); err != nil {
		return store.Org{}, fmt.Errorf("create org: %w", err)
	}
	now := s.now()
	var row sqlcgen.Org
	err := s.write(ctx, "create org", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateOrg(ctx, sqlcgen.CreateOrgParams{
			ID: idOr(o.ID, store.PrefixOrg), Slug: o.Slug, Name: o.Name,
			CreatedAt: tsOr(o.CreatedAt, now), UpdatedAt: tsOr(o.UpdatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.Org{}, err
	}
	return orgFrom(row), nil
}

// GetOrg implements store.Orgs.
func (s *Store) GetOrg(ctx context.Context, id string) (store.Org, error) {
	row, err := s.r.GetOrg(ctx, id)
	return one(s.d, "get org", row, err, orgFrom)
}

// GetOrgBySlug implements store.Orgs.
func (s *Store) GetOrgBySlug(ctx context.Context, slug string) (store.Org, error) {
	row, err := s.r.GetOrgBySlug(ctx, slug)
	return one(s.d, "get org by slug", row, err, orgFrom)
}

// ListOrgs implements store.Orgs.
func (s *Store) ListOrgs(ctx context.Context) ([]store.Org, error) {
	rows, err := s.r.ListOrgs(ctx)
	return many(s.d, "list orgs", rows, err, orgFrom)
}

// UpdateOrg implements store.Orgs.
func (s *Store) UpdateOrg(ctx context.Context, o store.Org) (store.Org, error) {
	if err := store.ValidateSlug(o.Slug); err != nil {
		return store.Org{}, fmt.Errorf("update org: %w", err)
	}
	if err := required("org name", o.Name); err != nil {
		return store.Org{}, fmt.Errorf("update org: %w", err)
	}
	var row sqlcgen.Org
	err := s.write(ctx, "update org", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateOrg(ctx, sqlcgen.UpdateOrgParams{Slug: o.Slug, Name: o.Name, UpdatedAt: s.now().UnixMilli(), ID: o.ID})
		return err
	})
	if err != nil {
		return store.Org{}, err
	}
	return orgFrom(row), nil
}

// DeleteOrg implements store.Orgs.
func (s *Store) DeleteOrg(ctx context.Context, id string) error {
	return s.deleteScoped(ctx, "delete org", store.ScopeOrg, id, func(q *sqlcgen.Queries) (int64, error) {
		return q.DeleteOrg(ctx, id)
	})
}

func normalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func validateUser(u store.User) error {
	if err := required("user email", u.Email); err != nil {
		return err
	}
	if !u.Role.Valid() {
		return fmt.Errorf("%w: invalid role %q", store.ErrInvalid, u.Role)
	}
	return nil
}

// CreateUser implements store.Users.
func (s *Store) CreateUser(ctx context.Context, u store.User) (store.User, error) {
	if err := validateUser(u); err != nil {
		return store.User{}, fmt.Errorf("create user: %w", err)
	}
	now := s.now()
	authSource := u.AuthSource
	if authSource == "" {
		authSource = "local"
	}
	var row sqlcgen.User
	err := s.write(ctx, "create user", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateUser(ctx, sqlcgen.CreateUserParams{
			ID: idOr(u.ID, store.PrefixUser), OrgID: u.OrgID, Email: normalizeEmail(u.Email), Name: u.Name,
			Role: string(u.Role), AuthSource: authSource, ExternalID: u.ExternalID, PasswordHash: u.PasswordHash,
			Disabled: u.Disabled, CreatedAt: tsOr(u.CreatedAt, now), UpdatedAt: tsOr(u.UpdatedAt, now),
			LastLoginAt: toMS(u.LastLoginAt),
		})
		return err
	})
	if err != nil {
		return store.User{}, err
	}
	return userFrom(row), nil
}

// GetUser implements store.Users.
func (s *Store) GetUser(ctx context.Context, id string) (store.User, error) {
	row, err := s.r.GetUser(ctx, id)
	return one(s.d, "get user", row, err, userFrom)
}

// GetUserByEmail implements store.Users. The email match is case-insensitive.
func (s *Store) GetUserByEmail(ctx context.Context, orgID, email string) (store.User, error) {
	// Postgres rejects such text with an error; no stored email can contain it.
	if cleanText(email) != email {
		return store.User{}, fmt.Errorf("get user by email: %w", store.ErrNotFound)
	}
	row, err := s.r.GetUserByEmail(ctx, sqlcgen.GetUserByEmailParams{OrgID: orgID, Email: normalizeEmail(email)})
	return one(s.d, "get user by email", row, err, userFrom)
}

// ListUsers implements store.Users.
func (s *Store) ListUsers(ctx context.Context, orgID string) ([]store.User, error) {
	rows, err := s.r.ListUsers(ctx, orgID)
	return many(s.d, "list users", rows, err, userFrom)
}

// UpdateUser implements store.Users.
func (s *Store) UpdateUser(ctx context.Context, u store.User) (store.User, error) {
	if err := validateUser(u); err != nil {
		return store.User{}, fmt.Errorf("update user: %w", err)
	}
	authSource := u.AuthSource
	if authSource == "" {
		authSource = "local"
	}
	var row sqlcgen.User
	err := s.write(ctx, "update user", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateUser(ctx, sqlcgen.UpdateUserParams{
			Email: normalizeEmail(u.Email), Name: u.Name, Role: string(u.Role), AuthSource: authSource,
			ExternalID: u.ExternalID, PasswordHash: u.PasswordHash, Disabled: u.Disabled,
			UpdatedAt: s.now().UnixMilli(), ID: u.ID,
		})
		return err
	})
	if err != nil {
		return store.User{}, err
	}
	return userFrom(row), nil
}

// DeleteUser implements store.Users.
func (s *Store) DeleteUser(ctx context.Context, id string) error {
	return s.del(ctx, "delete user", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteUser(ctx, id) })
}

// TouchUserLogin implements store.Users. It does not emit a change signal: a
// login time is not part of the config snapshot.
func (s *Store) TouchUserLogin(ctx context.Context, id string, at time.Time) error {
	return s.write(ctx, "touch user login", false, func(q *sqlcgen.Queries) error {
		n, err := q.TouchUserLogin(ctx, sqlcgen.TouchUserLoginParams{LastLoginAt: toMS(at), ID: id})
		if err != nil {
			return err
		}
		if n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// CreateTeam implements store.Teams.
func (s *Store) CreateTeam(ctx context.Context, t store.Team) (store.Team, error) {
	if err := store.ValidateSlug(t.Slug); err != nil {
		return store.Team{}, fmt.Errorf("create team: %w", err)
	}
	now := s.now()
	var row sqlcgen.Team
	err := s.write(ctx, "create team", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateTeam(ctx, sqlcgen.CreateTeamParams{
			ID: idOr(t.ID, store.PrefixTeam), OrgID: t.OrgID, Slug: t.Slug, Name: t.Name,
			CreatedAt: tsOr(t.CreatedAt, now), UpdatedAt: tsOr(t.UpdatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.Team{}, err
	}
	return teamFrom(row), nil
}

// GetTeam implements store.Teams.
func (s *Store) GetTeam(ctx context.Context, id string) (store.Team, error) {
	row, err := s.r.GetTeam(ctx, id)
	return one(s.d, "get team", row, err, teamFrom)
}

// ListTeams implements store.Teams.
func (s *Store) ListTeams(ctx context.Context, orgID string) ([]store.Team, error) {
	rows, err := s.r.ListTeams(ctx, orgID)
	return many(s.d, "list teams", rows, err, teamFrom)
}

// UpdateTeam implements store.Teams.
func (s *Store) UpdateTeam(ctx context.Context, t store.Team) (store.Team, error) {
	if err := store.ValidateSlug(t.Slug); err != nil {
		return store.Team{}, fmt.Errorf("update team: %w", err)
	}
	var row sqlcgen.Team
	err := s.write(ctx, "update team", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateTeam(ctx, sqlcgen.UpdateTeamParams{Slug: t.Slug, Name: t.Name, UpdatedAt: s.now().UnixMilli(), ID: t.ID})
		return err
	})
	if err != nil {
		return store.Team{}, err
	}
	return teamFrom(row), nil
}

// DeleteTeam implements store.Teams. Memberships cascade through the foreign
// key; policy and budget rows are removed in the same transaction.
func (s *Store) DeleteTeam(ctx context.Context, id string) error {
	return s.deleteScoped(ctx, "delete team", store.ScopeTeam, id, func(q *sqlcgen.Queries) (int64, error) {
		return q.DeleteTeam(ctx, id)
	})
}

// AddTeamMember implements store.Teams. An empty role defaults to member.
func (s *Store) AddTeamMember(ctx context.Context, m store.TeamMember) (store.TeamMember, error) {
	if m.Role == "" {
		m.Role = store.RoleMember
	}
	if !m.Role.Valid() {
		return store.TeamMember{}, fmt.Errorf("add team member: %w: invalid role %q", store.ErrInvalid, m.Role)
	}
	now := s.now()
	var row sqlcgen.TeamMember
	err := s.write(ctx, "add team member", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.AddTeamMember(ctx, sqlcgen.AddTeamMemberParams{
			TeamID: m.TeamID, UserID: m.UserID, Role: string(m.Role), CreatedAt: tsOr(m.CreatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.TeamMember{}, err
	}
	return memberFrom(row), nil
}

// RemoveTeamMember implements store.Teams.
func (s *Store) RemoveTeamMember(ctx context.Context, teamID, userID string) error {
	return s.del(ctx, "remove team member", func(q *sqlcgen.Queries) (int64, error) {
		return q.RemoveTeamMember(ctx, sqlcgen.RemoveTeamMemberParams{TeamID: teamID, UserID: userID})
	})
}

// ListTeamMembers implements store.Teams.
func (s *Store) ListTeamMembers(ctx context.Context, teamID string) ([]store.TeamMember, error) {
	rows, err := s.r.ListTeamMembers(ctx, teamID)
	return many(s.d, "list team members", rows, err, memberFrom)
}

// ListUserTeams implements store.Teams.
func (s *Store) ListUserTeams(ctx context.Context, userID string) ([]store.Team, error) {
	rows, err := s.r.ListUserTeams(ctx, userID)
	return many(s.d, "list user teams", rows, err, teamFrom)
}

// CreateServiceAccount implements store.ServiceAccounts.
func (s *Store) CreateServiceAccount(ctx context.Context, a store.ServiceAccount) (store.ServiceAccount, error) {
	if err := required("service account name", a.Name); err != nil {
		return store.ServiceAccount{}, fmt.Errorf("create service account: %w", err)
	}
	now := s.now()
	var row sqlcgen.ServiceAccount
	err := s.write(ctx, "create service account", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateServiceAccount(ctx, sqlcgen.CreateServiceAccountParams{
			ID: idOr(a.ID, store.PrefixServiceAccount), OrgID: a.OrgID, TeamID: a.TeamID, Name: a.Name,
			Disabled: a.Disabled, CreatedBy: a.CreatedBy,
			CreatedAt: tsOr(a.CreatedAt, now), UpdatedAt: tsOr(a.UpdatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.ServiceAccount{}, err
	}
	return serviceAccountFrom(row), nil
}

// GetServiceAccount implements store.ServiceAccounts.
func (s *Store) GetServiceAccount(ctx context.Context, id string) (store.ServiceAccount, error) {
	row, err := s.r.GetServiceAccount(ctx, id)
	return one(s.d, "get service account", row, err, serviceAccountFrom)
}

// ListServiceAccounts implements store.ServiceAccounts.
func (s *Store) ListServiceAccounts(ctx context.Context, orgID string) ([]store.ServiceAccount, error) {
	rows, err := s.r.ListServiceAccounts(ctx, orgID)
	return many(s.d, "list service accounts", rows, err, serviceAccountFrom)
}

// UpdateServiceAccount implements store.ServiceAccounts.
func (s *Store) UpdateServiceAccount(ctx context.Context, a store.ServiceAccount) (store.ServiceAccount, error) {
	if err := required("service account name", a.Name); err != nil {
		return store.ServiceAccount{}, fmt.Errorf("update service account: %w", err)
	}
	var row sqlcgen.ServiceAccount
	err := s.write(ctx, "update service account", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateServiceAccount(ctx, sqlcgen.UpdateServiceAccountParams{
			Name: a.Name, Disabled: a.Disabled, UpdatedAt: s.now().UnixMilli(), ID: a.ID,
		})
		return err
	})
	if err != nil {
		return store.ServiceAccount{}, err
	}
	return serviceAccountFrom(row), nil
}

// DeleteServiceAccount implements store.ServiceAccounts.
func (s *Store) DeleteServiceAccount(ctx context.Context, id string) error {
	return s.deleteScoped(ctx, "delete service account", store.ScopeServiceAccount, id, func(q *sqlcgen.Queries) (int64, error) {
		return q.DeleteServiceAccount(ctx, id)
	})
}
