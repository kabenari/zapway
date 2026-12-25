package admin

import (
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

type loginRequest struct {
	Email    string         `json:"email"`
	Password secrets.Secret `json:"password"`
}

type loginResponse struct {
	Token     string    `json:"token"`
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
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	key := ip + "|" + email
	if ok, retry := a.throttle.Allow(key); !ok {
		return apiError{Status: http.StatusTooManyRequests, Code: codeRateLimited, Message: "too many failed logins; try again later", RetryAfter: retry}
	}
	ctx := r.Context()

	var user store.User
	found := false
	orgs, err := a.st.ListOrgs(ctx)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if len(orgs) > 0 {
		u, err := a.st.GetUserByEmail(ctx, orgs[0].ID, email)
		switch {
		case err == nil:
			user, found = u, true
		case !errors.Is(err, store.ErrNotFound):
			return mapStoreError(opRead, err)
		}
	}
	if !found || user.Disabled || user.AuthSource != "local" || user.PasswordHash == "" {
		a.hasher.VerifyDummy(ctx, req.Password)
		a.throttle.Failure(key)
		return errInvalidCredentials()
	}
	ok, rehash, err := a.hasher.Verify(ctx, req.Password, user.PasswordHash)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A malformed stored hash is an operator problem; the caller sees a normal failure.
		a.log.Error("stored password hash unusable", "trace_id", traceIDFrom(ctx), "user_id", user.ID, "error", err)
		a.throttle.Failure(key)
		return errInvalidCredentials()
	}
	if !ok {
		a.throttle.Failure(key)
		return errInvalidCredentials()
	}
	a.throttle.Success(key)

	if rehash {
		// Best effort: a failure only means the old hash stays.
		if nh, err := a.hasher.Hash(ctx, req.Password); err == nil {
			cur := user
			cur.PasswordHash = nh
			if _, err := a.st.UpdateUser(ctx, cur); err != nil {
				a.log.Warn("password rehash not stored", "trace_id", traceIDFrom(ctx), "user_id", user.ID, "error", err)
			}
		}
	}
	if err := a.st.TouchUserLogin(ctx, user.ID, a.now()); err != nil {
		a.log.Warn("login time not recorded", "trace_id", traceIDFrom(ctx), "user_id", user.ID, "error", err)
	}

	token, sess := a.sessions.Create(user.ID, user.OrgID)
	setSessionCookie(w, r, token, int(sess.ExpiresAt.Sub(sess.CreatedAt).Seconds()))
	writeJSON(w, http.StatusOK, loginResponse{Token: token, ExpiresAt: sess.ExpiresAt.UTC(), User: toUserDTO(user)})
	return nil
}

func (a *api) logout(w http.ResponseWriter, r *http.Request) error {
	p := principalFrom(r.Context())
	a.sessions.Revoke(p.Token)
	setSessionCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// setSessionCookie sets (or, with maxAge -1, clears) the browser session
// cookie. It is always HttpOnly and SameSite=Strict. Secure is set when the
// request arrived over TLS or through a TLS-terminating proxy: a plain-HTTP
// development gateway must still be able to log in, so it cannot be constant.
func setSessionCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure follows the request scheme by design (see above)
		Name: cookieName, Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: secure, MaxAge: maxAge,
	})
}

func (a *api) me(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, http.StatusOK, toUserDTO(principalFrom(r.Context()).User))
	return nil
}
