package admin

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// RecoverAdmin gets a locked-out administrator back in. It is run on the
// server, by whoever can reach the database: it gives the local user with email
// a new random password, returned once, removes their second factor, enables
// them as an admin and ends their sessions.
func RecoverAdmin(ctx context.Context, st store.Store, h *auth.Hasher, email string, now time.Time) (secrets.Secret, error) {
	var none secrets.Secret
	email = strings.ToLower(strings.TrimSpace(email))
	orgs, err := st.ListOrgs(ctx)
	if err != nil {
		return none, err
	}
	if len(orgs) == 0 {
		return none, errors.New("this database has no organisation yet: start the gateway with GW_ADMIN_EMAIL and GW_ADMIN_PASSWORD")
	}
	u, err := st.GetUserByEmail(ctx, orgs[0].ID, email)
	if errors.Is(err, store.ErrNotFound) {
		return none, errors.New("no user has that e-mail address")
	}
	if err != nil {
		return none, err
	}
	if u.AuthSource != "local" {
		return none, errors.New("that user signs in through SSO, which holds their password")
	}
	password := secrets.NewSecret(rand.Text()) // 128 bits
	hash, err := h.Hash(ctx, password)
	if err != nil {
		return none, err
	}
	err = st.InTx(ctx, func(tx store.Store) error {
		cur, err := tx.GetUser(ctx, u.ID)
		if err != nil {
			return err
		}
		cur.PasswordHash, cur.Disabled, cur.Role = hash, false, store.RoleAdmin
		if _, err := tx.UpdateUser(ctx, cur); err != nil {
			return err
		}
		if err := removeSecondFactor(ctx, tx, u.ID); err != nil {
			return err
		}
		if err := tx.EndUserSessions(ctx, u.ID, now); err != nil {
			return err
		}
		_, err = tx.AppendAuditEvent(ctx, store.AuditEvent{OrgID: u.OrgID, TS: now, ActorType: actorSystem,
			Action: "user.recover", ResourceType: "user", ResourceID: u.ID})
		return err
	})
	if err != nil {
		return none, fmt.Errorf("recover admin: %w", err)
	}
	return password, nil
}
