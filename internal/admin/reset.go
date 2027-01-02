package admin

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// "Forgot password" by e-mail (WI-81). The link is built from GW_ADMIN_URL,
// never from the request, its token is stored hashed, works once and for
// resetTTL, and setting a new password signs nobody in: two-step login still
// applies.

const (
	resetTTL      = 30 * time.Minute
	resetCooldown = 2 * time.Minute // between e-mails to one account
	resetWindow   = 15 * time.Minute
	resetPerAddr  = 5 // requests, and confirmations, per address per window
	resetSenders  = 4 // e-mails being prepared at once
	resetTimeout  = 20 * time.Second
	maxTracked    = 10_000
)

// Mailer sends one plain-text e-mail.
type Mailer interface {
	SendMail(ctx context.Context, to *mail.Address, subject, body string) error
}

// limiter counts events per key in a fixed window, in memory.
type limiter struct {
	mu     sync.Mutex
	window time.Duration
	max    int
	m      map[string]limiterEntry
}

type limiterEntry struct {
	n     int
	until time.Time
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{max: max, window: window, m: map[string]limiterEntry{}}
}

// allow counts one event and returns the time to wait when over the limit. A
// full table refuses new keys rather than forgetting live ones.
func (l *limiter) allow(key string, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.m[key]
	if !now.Before(e.until) {
		if len(l.m) >= maxTracked {
			for k, v := range l.m {
				if !now.Before(v.until) {
					delete(l.m, k)
				}
			}
			if len(l.m) >= maxTracked {
				return l.window, false
			}
		}
		e = limiterEntry{until: now.Add(l.window)}
	}
	if e.n >= l.max {
		return e.until.Sub(now), false
	}
	e.n++
	l.m[key] = e
	return 0, true
}

func (a *api) resetEnabled() bool { return a.mailer != nil && a.adminURL != "" }

type authOptions struct {
	// PasswordReset says whether "forgot password" works on this gateway.
	PasswordReset bool `json:"password_reset"`
}

func (a *api) getAuthOptions(w http.ResponseWriter, _ *http.Request) error {
	writeJSON(w, http.StatusOK, authOptions{PasswordReset: a.resetEnabled()})
	return nil
}

func (a *api) limitReset(r *http.Request, what string) error {
	if wait, ok := a.resetByAddr.allow(what+a.clientIP(r), a.now()); !ok {
		return apiError{Status: http.StatusTooManyRequests, Code: codeRateLimited, Message: "too many requests; try again later", RetryAfter: wait}
	}
	return nil
}

type resetRequest struct {
	Email string `json:"email"`
}

// requestPasswordReset answers the same way, after the same work, for any
// address: looking the account up and sending happen after the answer.
func (a *api) requestPasswordReset(w http.ResponseWriter, r *http.Request) error {
	var req resetRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" || len(email) > maxEmailLen {
		return badRequest("email is required")
	}
	if !a.resetEnabled() {
		return conflict("password_reset_off", "password reset by e-mail is not set up on this gateway")
	}
	if err := a.limitReset(r, "ask "); err != nil {
		return err
	}
	ctx := context.WithoutCancel(r.Context())
	ip := a.clientIP(r)
	select {
	case a.resetSlots <- struct{}{}:
		a.background(func() {
			defer func() { <-a.resetSlots }()
			ctx, cancel := context.WithTimeout(ctx, resetTimeout)
			defer cancel()
			a.sendReset(ctx, email, ip)
		})
	default:
		a.log.Warn("password reset e-mail dropped: too many at once", "trace_id", traceIDFrom(ctx))
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

// sendReset does the work behind a reset request. It logs ids only.
func (a *api) sendReset(ctx context.Context, email, ip string) {
	orgs, err := a.st.ListOrgs(ctx)
	if err != nil || len(orgs) == 0 {
		return
	}
	u, err := a.st.GetUserByEmail(ctx, orgs[0].ID, email)
	if err != nil || u.Disabled || u.AuthSource != "local" || u.PasswordHash == "" {
		return
	}
	now := a.now()
	if _, ok := a.resetByUser.allow(u.ID, now); !ok {
		return
	}
	to, err := mail.ParseAddress(u.Email)
	if err != nil {
		return
	}
	token, hash := auth.NewResetToken()
	if err := a.st.SavePasswordReset(ctx, hash, u.ID, now.Add(resetTTL), now); err != nil {
		a.log.Error("password reset not stored", "user_id", u.ID, "error", err)
		return
	}
	// The token is in the fragment, which browsers send to no server.
	body := "Someone asked to reset the zapway password for this address.\r\n\r\n" +
		"Open this link within 30 minutes. It works once:\r\n" +
		strings.TrimRight(a.adminURL, "/") + "/reset-password#token=" + token + "\r\n\r\n" +
		"Two-step login, if you use it, still applies. If you did not ask for this, ignore this message."
	if err := a.mailer.SendMail(ctx, to, "zapway: reset your password", body); err != nil {
		a.log.Warn("password reset e-mail not sent", "user_id", u.ID, "error", err)
		return
	}
	a.appendAudit(ctx, store.AuditEvent{OrgID: u.OrgID, ActorType: actorAnonymous,
		Action: "user.password_reset_sent", ResourceType: "user", ResourceID: u.ID, IP: ip})
}

type resetConfirmRequest struct {
	Token    secrets.Secret `json:"token"`
	Password secrets.Secret `json:"password"`
}

func errResetLink() apiError {
	return apiError{Status: http.StatusBadRequest, Code: "invalid_reset_link", Message: "this link is invalid, used or expired: ask for a new one"}
}

// confirmPasswordReset sets a new password and ends every session of the user.
// It starts none.
func (a *api) confirmPasswordReset(w http.ResponseWriter, r *http.Request) error {
	var req resetConfirmRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := a.limitReset(r, "use "); err != nil {
		return err
	}
	ctx := r.Context()
	token := req.Token.Reveal()
	if token == "" || len(token) > 128 {
		return errResetLink()
	}
	hash := auth.HashResetToken(token)
	userID, err := a.st.GetPasswordReset(ctx, hash, a.now())
	if errors.Is(err, store.ErrNotFound) {
		return errResetLink()
	}
	if err != nil {
		return mapStoreError(opRead, err)
	}
	u, err := a.st.GetUser(ctx, userID)
	if err != nil || u.Disabled || u.AuthSource != "local" {
		return errResetLink()
	}
	// A refused password leaves the link usable.
	if err := checkPassword(req.Password, u.Email); err != nil {
		return err
	}
	newHash, err := a.hasher.Hash(ctx, req.Password)
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	a.userWrites.Lock()
	defer a.userWrites.Unlock()
	err = a.st.InTx(ctx, func(tx store.Store) error {
		ok, err := tx.TakePasswordReset(ctx, hash, a.now())
		if err != nil {
			return err
		}
		if !ok {
			return errResetLink()
		}
		cur, err := tx.GetUser(ctx, u.ID)
		if err != nil {
			return err
		}
		if cur.Disabled {
			return errResetLink()
		}
		cur.PasswordHash = newHash
		if _, err := tx.UpdateUser(ctx, cur); err != nil {
			return err
		}
		return tx.EndUserSessions(ctx, u.ID, a.now())
	})
	var refused apiError
	if errors.As(err, &refused) {
		return refused
	}
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	a.sessions.RevokeUser(u.ID)
	noteActor(ctx, u.OrgID, u)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
