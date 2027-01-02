package admin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

type loginRequest struct {
	Email    string         `json:"email"`
	Password secrets.Secret `json:"password"`
	// Code is an authenticator or recovery code, for a user with two-step login.
	Code secrets.Secret `json:"code"`
}

type loginResponse struct {
	// Token is left out for a browser, which uses the HttpOnly cookie.
	Token     string    `json:"token,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	User      userDTO   `json:"user"`
}

func errInvalidCredentials() apiError {
	return apiError{Status: http.StatusUnauthorized, Code: codeLoginFailed, Message: "invalid email or password"}
}

// login checks a local email and password and starts a session. Every failure
// shape (unknown user, wrong password, disabled user, empty hash, non-local
// user) returns the same response, and the unknown-user path still burns one
// hash so timing does not tell them apart.
func (a *api) login(w http.ResponseWriter, r *http.Request) error {
	var req loginRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" || req.Password.IsZero() {
		return badRequest("email and password are required")
	}
	if len(email) > 320 || len(req.Password.Reveal()) > 4*1024 {
		return badRequest("email or password is too long")
	}
	ip := a.clientIP(r)
	ctx := r.Context()

	if err := a.throttlePassword(ctx, ip, email); err != nil {
		return err
	}

	var user store.User
	found := false
	orgs, err := a.st.ListOrgs(ctx)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if len(orgs) > 0 {
		noteActor(ctx, orgs[0].ID, store.User{})
		u, err := a.st.GetUserByEmail(ctx, orgs[0].ID, email)
		switch {
		case err == nil:
			user, found = u, true
			noteActor(ctx, u.OrgID, u)
		case !errors.Is(err, store.ErrNotFound):
			return mapStoreError(opRead, err)
		}
	}
	if !found || user.Disabled || user.AuthSource != "local" || user.PasswordHash == "" {
		a.hasher.VerifyDummy(ctx, req.Password)
		return errInvalidCredentials()
	}
	ok, rehash, err := a.hasher.Verify(ctx, req.Password, user.PasswordHash)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A malformed stored hash is an operator problem; the caller sees a normal failure.
		a.log.Error("stored password hash unusable", "trace_id", traceIDFrom(ctx), "user_id", user.ID, "error", err)
		return errInvalidCredentials()
	}
	if !ok {
		return errInvalidCredentials()
	}
	a.throttle.Success(ip, email)

	// The right password alone gives no session to a user with two-step login.
	sec, err := a.st.GetUserSecurity(ctx, user.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if sec.TOTPEnabled {
		if req.Code.IsZero() {
			return apiError{Status: http.StatusUnauthorized, Code: codeSecondFactorRequired, Message: "enter the code from your authenticator app, or a recovery code"}
		}
		if len(req.Code.Reveal()) > 64 {
			return badRequest("code is too long")
		}
		if err := a.checkSecondFactor(ctx, ip, user, sec, req.Code.Reveal()); err != nil {
			return err
		}
	}

	var newHash string
	if rehash {
		// Best effort: a failure only means the old hash stays.
		newHash, _ = a.hasher.Hash(ctx, req.Password)
	}
	token, sess, err := a.startSession(ctx, user, newHash)
	if err != nil {
		return err
	}
	if err := a.st.TouchUserLogin(ctx, user.ID, a.now()); err != nil {
		a.log.Warn("login time not recorded", "trace_id", traceIDFrom(ctx), "user_id", user.ID, "error", err)
	}

	a.setSessionCookie(w, r, token, int(sess.ExpiresAt.Sub(sess.CreatedAt).Seconds()))
	if fromBrowser(r) {
		token = ""
	}
	dto := toUserDTO(user)
	if dto.TwoStepRequired, err = a.twoStepRequired(ctx, user, sec); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, loginResponse{Token: token, ExpiresAt: sess.ExpiresAt.UTC(), User: dto})
	return nil
}

func (a *api) logout(w http.ResponseWriter, r *http.Request) error {
	p := principalFrom(r.Context())
	a.sessions.Revoke(p.Token)
	a.setSessionCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// clientIP is the caller's address: the peer, or what a trusted proxy reports.
func (a *api) clientIP(r *http.Request) string { return a.proxies.IP(r) }

// fromBrowser reports whether a browser sent the request. Browsers put Origin,
// and current ones Sec-Fetch-Mode, on every POST; command line clients do not.
func fromBrowser(r *http.Request) bool {
	return r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Mode") != ""
}

// throttlePassword counts a password attempt. It refuses a blocked address and
// waits out the delay of an account that is being guessed.
func (a *api) throttlePassword(ctx context.Context, ip, email string) error {
	v := a.throttle.Attempt(ip, email)
	if v.Blocked {
		return apiError{Status: http.StatusTooManyRequests, Code: codeRateLimited, Message: "too many failed logins; try again later", RetryAfter: v.RetryAfter}
	}
	if v.Delay > 0 {
		return a.sleep(ctx, v.Delay)
	}
	return nil
}

// startSession creates a session for a user whose password was just checked.
// It holds the user write lock and reads the user again, so a session cannot
// outlive a password change or a disable that happened during the check.
// newHash, when set, replaces the stored hash.
func (a *api) startSession(ctx context.Context, checked store.User, newHash string) (string, auth.Session, error) {
	a.userWrites.Lock()
	defer a.userWrites.Unlock()
	cur, err := a.st.GetUser(ctx, checked.ID)
	if errors.Is(err, store.ErrNotFound) {
		return "", auth.Session{}, errInvalidCredentials()
	}
	if err != nil {
		return "", auth.Session{}, mapStoreError(opRead, err)
	}
	if cur.Disabled || cur.PasswordHash != checked.PasswordHash {
		return "", auth.Session{}, errInvalidCredentials()
	}
	if newHash != "" {
		cur.PasswordHash = newHash
		if _, err := a.st.UpdateUser(ctx, cur); err != nil {
			a.log.Warn("password rehash not stored", "trace_id", traceIDFrom(ctx), "user_id", cur.ID, "error", err)
		}
	}
	token, sess := a.sessions.Create(cur.ID, cur.OrgID)
	return token, sess, nil
}

type passwordChangeRequest struct {
	CurrentPassword secrets.Secret `json:"current_password"`
	NewPassword     secrets.Secret `json:"new_password"`
}

// changePassword sets the caller's own password and ends their other sessions.
// A wrong current password is a 400, not a 401: the session itself is fine.
func (a *api) changePassword(w http.ResponseWriter, r *http.Request) error {
	var req passwordChangeRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.CurrentPassword.IsZero() || len(req.CurrentPassword.Reveal()) > 4*1024 {
		return badRequest("current_password is required")
	}
	ctx := r.Context()
	p := principalFrom(ctx)
	u := p.User
	if err := checkPassword(req.NewPassword, u.Email); err != nil {
		return err
	}
	if u.AuthSource != "local" || u.PasswordHash == "" {
		return badRequest("only a local user has a password")
	}
	ip := a.clientIP(r)
	if err := a.throttlePassword(ctx, ip, u.Email); err != nil {
		return err
	}
	wrong := apiError{Status: http.StatusBadRequest, Code: codeLoginFailed, Message: "current password is incorrect"}
	ok, _, err := a.hasher.Verify(ctx, req.CurrentPassword, u.PasswordHash)
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	if !ok {
		return wrong
	}
	a.throttle.Success(ip, u.Email)
	hash, err := a.hasher.Hash(ctx, req.NewPassword)
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}

	a.userWrites.Lock()
	defer a.userWrites.Unlock()
	cur, err := a.st.GetUser(ctx, u.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if cur.Disabled || cur.PasswordHash != u.PasswordHash {
		return wrong // changed while we were checking
	}
	cur.PasswordHash = hash
	if _, err := a.st.UpdateUser(ctx, cur); err != nil {
		return mapStoreError(opWrite, err)
	}
	// A reset link asked for before the change must not undo it.
	if err := a.st.DropPasswordResets(ctx, u.ID); err != nil {
		return mapStoreError(opWrite, err)
	}
	a.sessions.RevokeOthers(u.ID, p.Token)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// setSessionCookie sets (or, with maxAge -1, clears) the browser session
// cookie. It is always HttpOnly and SameSite=Strict. Secure is set when the
// connection is TLS or the configured public URL is https; request headers
// have no say. A plain-HTTP development gateway must still be able to log in,
// so it cannot be constant.
func (a *api) setSessionCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	secure := r.TLS != nil || strings.HasPrefix(strings.ToLower(a.publicURL), "https://")
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure follows the configured scheme by design (see above)
		Name: cookieName, Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: secure, MaxAge: maxAge,
	})
}

func (a *api) me(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := principalFrom(ctx).User
	sec, err := a.st.GetUserSecurity(ctx, u.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	dto := toUserDTO(u)
	dto.TwoStep = sec.TOTPEnabled
	if dto.TwoStepRequired, err = a.twoStepRequired(ctx, u, sec); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, dto)
	return nil
}
