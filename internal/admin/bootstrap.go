package admin

import (
	"context"
	"errors"
	"fmt"

	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// BootstrapOptions carries the first-admin credentials from the environment.
type BootstrapOptions struct {
	Email    string // already trimmed and lower-cased; "" means "no credentials given"
	Password secrets.Secret
}

// BootstrapResult says what Bootstrap did.
type BootstrapResult struct {
	OrgID      string
	UserID     string // "" when no admin was created
	OrgCreated bool
	Created    bool // an admin user was created by this call
}

// ErrNoAdmin means no admin user exists and no credentials were supplied.
var ErrNoAdmin = errors.New("admin: no admin user exists")

// Bootstrap makes sure an org exists and, when no admin exists yet, creates
// the first one. The environment never overwrites an existing admin. With no
// org it creates "default"; otherwise it uses the oldest, which matches the
// single-org OSS model and a database seeded by scripts/seed.
func Bootstrap(ctx context.Context, st store.Store, h *auth.Hasher, o BootstrapOptions) (BootstrapResult, error) {
	var res BootstrapResult
	org, created, err := ensureOrg(ctx, st)
	if err != nil {
		return res, err
	}
	res.OrgID, res.OrgCreated = org.ID, created

	has, err := hasAdmin(ctx, st, org.ID)
	if err != nil {
		return res, err
	}
	if has {
		return res, nil
	}
	if o.Email == "" {
		return res, ErrNoAdmin
	}
	if err := auth.ValidatePassword(o.Password); err != nil {
		return res, err
	}
	// Only a new admin is checked: an existing password keeps working.
	if auth.IsCommonPassword(o.Password.Reveal(), o.Email) {
		return res, fmt.Errorf("%w: GW_ADMIN_PASSWORD is too common or easy to guess", auth.ErrPasswordPolicy)
	}
	// PBKDF2 is slow: hash outside any transaction so the SQLite writer is not held.
	hash, err := h.Hash(ctx, o.Password)
	if err != nil {
		return res, fmt.Errorf("admin bootstrap: hash password: %w", err)
	}
	err = st.InTx(ctx, func(tx store.Store) error {
		has, err := hasAdmin(ctx, tx, org.ID)
		if err != nil || has {
			return err
		}
		u, err := tx.CreateUser(ctx, store.User{OrgID: org.ID, Email: o.Email, Name: "Admin",
			Role: store.RoleAdmin, AuthSource: "local", PasswordHash: hash})
		if err != nil {
			return err
		}
		res.UserID, res.Created = u.ID, true
		_, err = tx.AppendAuditEvent(ctx, store.AuditEvent{OrgID: org.ID, ActorType: actorSystem,
			Action: "user.bootstrap", ResourceType: "user", ResourceID: u.ID})
		return err
	})
	if err != nil {
		return res, fmt.Errorf("admin bootstrap: create admin: %w", err)
	}
	return res, nil
}

func ensureOrg(ctx context.Context, st store.Store) (org store.Org, created bool, err error) {
	orgs, err := st.ListOrgs(ctx)
	if err != nil {
		return store.Org{}, false, fmt.Errorf("admin bootstrap: list orgs: %w", err)
	}
	if len(orgs) > 0 {
		return orgs[0], false, nil
	}
	org, err = st.CreateOrg(ctx, store.Org{Slug: "default", Name: "Default"})
	if errors.Is(err, store.ErrConflict) { // a concurrent bootstrap won
		org, err = st.GetOrgBySlug(ctx, "default")
		return org, false, err
	}
	if err != nil {
		return store.Org{}, false, fmt.Errorf("admin bootstrap: create org: %w", err)
	}
	return org, true, nil
}

func hasAdmin(ctx context.Context, st store.Store, orgID string) (bool, error) {
	users, err := st.ListUsers(ctx, orgID)
	if err != nil {
		return false, fmt.Errorf("admin bootstrap: list users: %w", err)
	}
	for _, u := range users {
		if u.Role == store.RoleAdmin {
			return true, nil
		}
	}
	return false, nil
}
