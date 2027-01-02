package admin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// Two-step login (WI-81): an authenticator app (RFC 6238) and one-time
// recovery codes. The authenticator secret is shown once, at enrolment, and
// stored sealed with the master key; recovery codes are shown once and stored
// as hashes.

const (
	codeSecondFactorRequired = "second_factor_required"
	codeInvalidCode          = "invalid_code"
	codeTwoStepRequired      = "two_step_required"
)

// unenrolledOps are what a user may still call when two-step login is required
// and they have not set it up.
var unenrolledOps = map[string]bool{
	"getMe": true, "logout": true, "changePassword": true,
	"getTwoStep": true, "startTwoStep": true, "confirmTwoStep": true,
}

// TOTPSecretLabel is the label a user's authenticator secret is sealed under.
func TOTPSecretLabel(userID string) string { return "totp:" + userID }

// twoStepRequired reports whether u must set up two-step login before doing
// anything else. It is never true without a master key, which enrolment needs,
// so the setting cannot lock anybody out.
func (a *api) twoStepRequired(ctx context.Context, u store.User, sec store.UserSecurity) (bool, error) {
	if sec.TOTPEnabled || u.AuthSource != "local" || a.cipher == nil {
		return false, nil
	}
	on, err := a.requireSetting(ctx)
	if err != nil {
		return false, err
	}
	return on, nil
}

// checkSecondFactor accepts an authenticator code, once, or a recovery code,
// once. Wrong codes are slowed like wrong passwords, and after
// store.MaxTOTPFailures in a row the authenticator is refused.
func (a *api) checkSecondFactor(ctx context.Context, ip string, u store.User, sec store.UserSecurity, code string) error {
	v := a.codeThrottle.Attempt(ip, u.ID)
	if v.Blocked {
		return apiError{Status: http.StatusTooManyRequests, Code: codeRateLimited, Message: "too many wrong codes; try again later", RetryAfter: v.RetryAfter}
	}
	if v.Delay > 0 {
		if err := a.sleep(ctx, v.Delay); err != nil {
			return err
		}
	}
	wrong := apiError{Status: http.StatusUnauthorized, Code: codeInvalidCode, Message: "that code is wrong, or was used before"}
	ok := false
	if auth.IsTOTPCode(code) {
		if a.cipher == nil {
			return conflict(codeMasterKeyMissing, "GW_MASTER_KEY is not set, so authenticator codes cannot be checked: use a recovery code")
		}
		allowed, err := a.st.CountTOTPAttempt(ctx, u.ID)
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		if !allowed {
			return apiError{Status: http.StatusUnauthorized, Code: codeInvalidCode, Message: "too many wrong codes in a row: use a recovery code, or ask an administrator to reset two-step login"}
		}
		secret, err := a.cipher.Open(sec.TOTPSecret, TOTPSecretLabel(u.ID))
		if err != nil {
			a.log.Error("authenticator secret cannot be opened", "trace_id", traceIDFrom(ctx), "user_id", u.ID, "error", err)
			return conflict(codeMasterKeyMissing, "the stored authenticator secret cannot be read: use a recovery code")
		}
		if step, match := auth.VerifyTOTP(string(secret), code, a.now()); match {
			if ok, err = a.st.UseTOTPStep(ctx, u.ID, step); err != nil {
				return mapStoreError(opWrite, err)
			}
		}
	} else {
		used, err := a.st.UseRecoveryCode(ctx, u.ID, auth.HashRecoveryCode(u.ID, code))
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		ok = used
	}
	if !ok {
		return wrong
	}
	a.codeThrottle.Success(ip, u.ID)
	return nil
}

func conflict(code, msg string) apiError {
	return apiError{Status: http.StatusConflict, Code: code, Message: msg}
}

type twoStepStatus struct {
	Enabled           bool `json:"enabled"`
	RecoveryCodesLeft int  `json:"recovery_codes_left"`
	// Required means the caller can do nothing else until it is set up.
	Required bool `json:"required"`
	// Available is false without GW_MASTER_KEY.
	Available bool `json:"available"`
}

func (a *api) getTwoStep(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := principalFrom(ctx).User
	sec, err := a.st.GetUserSecurity(ctx, u.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	left, err := a.st.CountRecoveryCodes(ctx, u.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	required, err := a.twoStepRequired(ctx, u, sec)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, twoStepStatus{Enabled: sec.TOTPEnabled, RecoveryCodesLeft: left, Required: required,
		Available: a.cipher != nil && u.AuthSource == "local"})
	return nil
}

type passwordAndCode struct {
	Password secrets.Secret `json:"password"`
	Code     secrets.Secret `json:"code"`
}

// confirmPassword checks the caller's own password again before their second
// factor changes, throttled like a login.
func (a *api) confirmPassword(ctx context.Context, ip string, u store.User, p secrets.Secret) error {
	if u.AuthSource != "local" || u.PasswordHash == "" {
		return badRequest("only a local user has two-step login here")
	}
	if p.IsZero() || len(p.Reveal()) > 4*1024 {
		return badRequest("password is required")
	}
	if err := a.throttlePassword(ctx, ip, u.Email); err != nil {
		return err
	}
	ok, _, err := a.hasher.Verify(ctx, p, u.PasswordHash)
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	if !ok {
		// 400, not 401: the session itself is fine.
		return apiError{Status: http.StatusBadRequest, Code: codeLoginFailed, Message: "password is incorrect"}
	}
	a.throttle.Success(ip, u.Email)
	return nil
}

type twoStepSetup struct {
	Secret     string `json:"secret"`
	OtpauthURL string `json:"otpauth_url"`
}

// startTwoStep makes a new authenticator secret. It takes effect when
// confirmTwoStep proves the app has it.
func (a *api) startTwoStep(w http.ResponseWriter, r *http.Request) error {
	var req passwordAndCode
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	ctx := r.Context()
	u := principalFrom(ctx).User
	if a.cipher == nil {
		return conflict(codeMasterKeyMissing, "set GW_MASTER_KEY to use two-step login")
	}
	if err := a.confirmPassword(ctx, a.clientIP(r), u, req.Password); err != nil {
		return err
	}
	a.userWrites.Lock()
	defer a.userWrites.Unlock()
	sec, err := a.st.GetUserSecurity(ctx, u.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if sec.TOTPEnabled {
		return conflict("two_step_enabled", "two-step login is already on: turn it off first")
	}
	secret := auth.NewTOTPSecret()
	sealed, err := a.cipher.Seal([]byte(secret), TOTPSecretLabel(u.ID))
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	if err := a.st.SaveTOTP(ctx, u.ID, sealed, false); err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusOK, twoStepSetup{Secret: secret, OtpauthURL: auth.TOTPURL(secret, u.Email)})
	return nil
}

type recoveryCodesResponse struct {
	RecoveryCodes []string `json:"recovery_codes"`
}

func (a *api) newRecoveryCodes(ctx context.Context, st store.Store, userID string) ([]string, error) {
	codes := auth.NewRecoveryCodes()
	hashes := make([]string, len(codes))
	for i, c := range codes {
		hashes[i] = auth.HashRecoveryCode(userID, c)
	}
	return codes, st.SetRecoveryCodes(ctx, userID, hashes)
}

// confirmTwoStep turns two-step login on once a code from the app is right,
// returns the recovery codes and ends the caller's other sessions.
func (a *api) confirmTwoStep(w http.ResponseWriter, r *http.Request) error {
	var req passwordAndCode
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	ctx := r.Context()
	p := principalFrom(ctx)
	u := p.User
	if a.cipher == nil {
		return conflict(codeMasterKeyMissing, "set GW_MASTER_KEY to use two-step login")
	}
	ip := a.clientIP(r)
	if v := a.codeThrottle.Attempt(ip, u.ID); v.Blocked {
		return apiError{Status: http.StatusTooManyRequests, Code: codeRateLimited, Message: "too many wrong codes; try again later", RetryAfter: v.RetryAfter}
	}
	a.userWrites.Lock()
	defer a.userWrites.Unlock()
	sec, err := a.st.GetUserSecurity(ctx, u.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if sec.TOTPEnabled || sec.TOTPSecret == "" {
		return conflict("no_pending_setup", "start the setup again")
	}
	secret, err := a.cipher.Open(sec.TOTPSecret, TOTPSecretLabel(u.ID))
	if err != nil {
		return conflict("no_pending_setup", "start the setup again")
	}
	step, ok := auth.VerifyTOTP(string(secret), req.Code.Reveal(), a.now())
	if !ok {
		// 400: a 401 would sign the browser out.
		return apiError{Status: http.StatusBadRequest, Code: codeInvalidCode, Message: "that code is wrong: check the time on your phone"}
	}
	var codes []string
	err = a.st.InTx(ctx, func(tx store.Store) error {
		if err := tx.SaveTOTP(ctx, u.ID, sec.TOTPSecret, true); err != nil {
			return err
		}
		if _, err := tx.UseTOTPStep(ctx, u.ID, step); err != nil {
			return err
		}
		codes, err = a.newRecoveryCodes(ctx, tx, u.ID)
		return err
	})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	a.codeThrottle.Success(ip, u.ID)
	a.sessions.RevokeOthers(u.ID, p.Token)
	writeJSON(w, http.StatusOK, recoveryCodesResponse{codes})
	return nil
}

// authorizeFactorChange wants the password and a current code.
func (a *api) authorizeFactorChange(w http.ResponseWriter, r *http.Request) (store.User, error) {
	var req passwordAndCode
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return store.User{}, err
	}
	ctx := r.Context()
	u := principalFrom(ctx).User
	ip := a.clientIP(r)
	if err := a.confirmPassword(ctx, ip, u, req.Password); err != nil {
		return u, err
	}
	sec, err := a.st.GetUserSecurity(ctx, u.ID)
	if err != nil {
		return u, mapStoreError(opRead, err)
	}
	if !sec.TOTPEnabled {
		return u, conflict("two_step_off", "two-step login is not on")
	}
	if err := a.checkSecondFactor(ctx, ip, u, sec, req.Code.Reveal()); err != nil {
		if ae := asAPIError(err); ae.Code == codeInvalidCode {
			ae.Status = http.StatusBadRequest
			return u, ae
		}
		return u, err
	}
	return u, nil
}

func (a *api) replaceRecoveryCodes(w http.ResponseWriter, r *http.Request) error {
	u, err := a.authorizeFactorChange(w, r)
	if err != nil {
		return err
	}
	codes, err := a.newRecoveryCodes(r.Context(), a.st, u.ID)
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusOK, recoveryCodesResponse{codes})
	return nil
}

func removeSecondFactor(ctx context.Context, st store.Store, userID string) error {
	if err := st.SaveTOTP(ctx, userID, "", false); err != nil {
		return err
	}
	return st.SetRecoveryCodes(ctx, userID, nil)
}

func (a *api) disableTwoStep(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if on, err := a.requireSetting(ctx); err != nil {
		return err
	} else if on && a.cipher != nil {
		return conflict(codeTwoStepRequired, "two-step login is required here and cannot be turned off")
	}
	u, err := a.authorizeFactorChange(w, r)
	if err != nil {
		return err
	}
	if err := removeSecondFactor(ctx, a.st, u.ID); err != nil {
		return mapStoreError(opWrite, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// resetUserTwoStep lets an admin remove another user's second factor, for a
// lost phone. It ends that user's sessions.
func (a *api) resetUserTwoStep(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u, err := a.orgUser(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if u.ID == principalFrom(ctx).User.ID {
		return badRequest("turn your own two-step login off with your password and a code")
	}
	err = a.st.InTx(ctx, func(tx store.Store) error {
		if err := removeSecondFactor(ctx, tx, u.ID); err != nil {
			return err
		}
		return tx.EndUserSessions(ctx, u.ID, a.now())
	})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	a.sessions.RevokeUser(u.ID)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *api) requireSetting(ctx context.Context) (bool, error) {
	v, err := a.st.GetSetting(ctx, store.SettingRequireTwoStep)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, mapStoreError(opRead, err)
	}
	return v == "on", nil
}

type signInSettings struct {
	RequireTwoStep bool `json:"require_two_step"`
	// Available is false without GW_MASTER_KEY: the requirement is then not
	// enforced and cannot be turned on.
	Available bool `json:"available"`
}

func (a *api) getSignInSettings(w http.ResponseWriter, r *http.Request) error {
	on, err := a.requireSetting(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, signInSettings{RequireTwoStep: on, Available: a.cipher != nil})
	return nil
}

type signInSettingsRequest struct {
	RequireTwoStep *bool `json:"require_two_step"`
}

func (a *api) putSignInSettings(w http.ResponseWriter, r *http.Request) error {
	var req signInSettingsRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.RequireTwoStep == nil {
		return badRequest("require_two_step is required")
	}
	ctx := r.Context()
	value := "off"
	if *req.RequireTwoStep {
		if a.cipher == nil {
			return conflict(codeMasterKeyMissing, "set GW_MASTER_KEY to use two-step login")
		}
		// The admin proves it works before everyone has to use it.
		u := principalFrom(ctx).User
		sec, err := a.st.GetUserSecurity(ctx, u.ID)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		if u.AuthSource == "local" && !sec.TOTPEnabled {
			return conflict(codeTwoStepRequired, "set up your own two-step login first")
		}
		value = "on"
	}
	if err := a.st.SetSetting(ctx, store.SettingRequireTwoStep, value); err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusOK, signInSettings{RequireTwoStep: value == "on", Available: a.cipher != nil})
	return nil
}

// sessionEnded reports whether a reset ended a session created at created.
func sessionEnded(sec store.UserSecurity, created time.Time) bool {
	return !sec.SessionsEndedAt.IsZero() && created.UnixMilli() <= sec.SessionsEndedAt.UnixMilli()
}
