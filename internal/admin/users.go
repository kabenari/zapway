package admin

import (
	"context"
	"net/http"
	"strings"
	"unicode"

	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

const (
	maxEmailLen    = 320
	maxUserNameLen = 120

	codeLastAdmin = "last_admin"
)

// orgUser loads a user and reports one in another org as not found.
func (a *api) orgUser(ctx context.Context, st store.Store, id string) (store.User, error) {
	u, err := st.GetUser(ctx, id)
	if err != nil {
		return store.User{}, mapStoreError(opRead, err)
	}
	if u.OrgID != principalFrom(ctx).User.OrgID {
		return store.User{}, notFound()
	}
	return u, nil
}

func checkRole(s string) (store.Role, error) {
	if r := store.Role(s); r.Valid() {
		return r, nil
	}
	return "", badRequest("role must be admin, member or viewer")
}

func checkUserName(s string) error {
	if s == "" || !validLabel(s, maxUserNameLen) {
		return badRequest("name must be 1-120 characters without control characters")
	}
	return nil
}

func checkPassword(p secrets.Secret, email string) error {
	if err := auth.ValidatePassword(p); err != nil {
		return badRequest("password must be 12-256 characters")
	}
	if auth.IsCommonPassword(p.Reveal(), email) {
		return badRequest("that password is too common or easy to guess: try a few unrelated words")
	}
	return nil
}

// checkOtherAdmin refuses a change that would take away the last enabled admin
// who can log in. cur is the user being demoted, disabled or deleted.
func checkOtherAdmin(ctx context.Context, st store.Store, cur store.User) error {
	users, err := st.ListUsers(ctx, cur.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	for _, u := range users {
		if u.ID != cur.ID && u.Role == store.RoleAdmin && !u.Disabled && u.AuthSource == "local" && u.PasswordHash != "" {
			return nil
		}
	}
	return apiError{Status: http.StatusConflict, Code: codeLastAdmin, Message: "the organisation needs at least one enabled administrator"}
}

func (a *api) listUsers(w http.ResponseWriter, r *http.Request) error {
	items, err := a.st.ListUsers(r.Context(), principalFrom(r.Context()).User.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	secs, err := a.st.ListUserSecurity(r.Context())
	if err != nil {
		return mapStoreError(opRead, err)
	}
	twoStep := map[string]bool{}
	for _, s := range secs {
		twoStep[s.UserID] = s.TOTPEnabled
	}
	page, err := paginate(items, func(u store.User) string { return u.ID }, r.URL.Query(),
		func(u store.User) any {
			d := toAccountDTO(u)
			d.TwoStep = twoStep[u.ID]
			return d
		})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (a *api) getUser(w http.ResponseWriter, r *http.Request) error {
	u, err := a.orgUser(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toAccountDTO(u))
	return nil
}

type userCreateRequest struct {
	Email    string         `json:"email"`
	Name     string         `json:"name"`
	Role     string         `json:"role"`
	Password secrets.Secret `json:"password"`
}

// createUser adds a local user. The password is hashed here and never returned.
func (a *api) createUser(w http.ResponseWriter, r *http.Request) error {
	var req userCreateRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" || domain == "" || len(email) > maxEmailLen ||
		strings.ContainsFunc(email, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) {
		return badRequest("email must be an email address")
	}
	if err := checkUserName(req.Name); err != nil {
		return err
	}
	role, err := checkRole(req.Role)
	if err != nil {
		return err
	}
	if err := checkPassword(req.Password, email); err != nil {
		return err
	}
	ctx := r.Context()
	hash, err := a.hasher.Hash(ctx, req.Password)
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	u, err := a.st.CreateUser(ctx, store.User{OrgID: principalFrom(ctx).User.OrgID, Email: email, Name: req.Name,
		Role: role, AuthSource: "local", PasswordHash: hash})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, toAccountDTO(u))
	return nil
}

type userPatchRequest struct {
	Name     *string         `json:"name"`
	Role     *string         `json:"role"`
	Disabled *bool           `json:"disabled"`
	Password *secrets.Secret `json:"password"`
}

// updateUser changes a user. Disabling one or setting a password ends their
// sessions. A role change needs no revocation: authenticate reads the role from
// the store on every request.
func (a *api) updateUser(w http.ResponseWriter, r *http.Request) error {
	var req userPatchRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Name != nil {
		if err := checkUserName(*req.Name); err != nil {
			return err
		}
	}
	var role store.Role
	if req.Role != nil {
		var err error
		if role, err = checkRole(*req.Role); err != nil {
			return err
		}
	}
	ctx := r.Context()
	var hash string
	if req.Password != nil {
		cur, err := a.orgUser(ctx, a.st, r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := checkPassword(*req.Password, cur.Email); err != nil {
			return err
		}
		// PBKDF2 is slow: hash outside the transaction.
		if hash, err = a.hasher.Hash(ctx, *req.Password); err != nil {
			return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
		}
	}

	a.userWrites.Lock()
	defer a.userWrites.Unlock()
	var out store.User
	err := a.st.InTx(ctx, func(tx store.Store) error {
		cur, err := a.orgUser(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		// The password change route asks for the current password; this one
		// does not, so it is for other people only.
		if req.Password != nil && cur.ID == principalFrom(ctx).User.ID {
			return forbidden("change your own password with POST /auth/password")
		}
		next := cur
		if req.Name != nil {
			next.Name = *req.Name
		}
		if req.Role != nil {
			next.Role = role
		}
		if req.Disabled != nil {
			next.Disabled = *req.Disabled
		}
		if req.Password != nil {
			if err := tx.DropPasswordResets(ctx, cur.ID); err != nil {
				return mapStoreError(opWrite, err)
			}
			if cur.AuthSource != "local" {
				return badRequest("only a local user has a password")
			}
			next.PasswordHash = hash
		}
		if cur.Role == store.RoleAdmin && !cur.Disabled && (next.Role != store.RoleAdmin || next.Disabled) {
			if err := checkOtherAdmin(ctx, tx, cur); err != nil {
				return err
			}
		}
		if out, err = tx.UpdateUser(ctx, next); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if out.Disabled || req.Password != nil {
		a.sessions.RevokeUser(out.ID)
	}
	writeJSON(w, http.StatusOK, toAccountDTO(out))
	return nil
}

// deleteUser removes a user and their team memberships. A user who still owns
// keys cannot be deleted.
func (a *api) deleteUser(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a.userWrites.Lock()
	defer a.userWrites.Unlock()
	var id string
	err := a.st.InTx(ctx, func(tx store.Store) error {
		cur, err := a.orgUser(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if cur.Role == store.RoleAdmin && !cur.Disabled {
			if err := checkOtherAdmin(ctx, tx, cur); err != nil {
				return err
			}
		}
		id = cur.ID
		if err := tx.DeleteUser(ctx, cur.ID); err != nil {
			return mapStoreError(opDelete, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	a.sessions.RevokeUser(id)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
