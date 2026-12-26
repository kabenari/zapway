package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// Metadata limits match the data plane's x-gw-metadata header.
const (
	maxMetadataKeys  = 16
	maxMetadataKey   = 64
	maxMetadataValue = 256
	maxKeyNameLen    = 120
)

// scoped reports whether the caller sees only their own keys and teams. It is
// true for every role that does not read the whole org.
func scoped(u store.User) bool {
	return u.Role != store.RoleAdmin && u.Role != store.RoleViewer
}

// userTeamIDs returns the ids of the caller's teams.
func userTeamIDs(ctx context.Context, st store.Store) (map[string]bool, error) {
	teams, err := st.ListUserTeams(ctx, principalFrom(ctx).User.ID)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	ids := make(map[string]bool, len(teams))
	for _, t := range teams {
		ids[t.ID] = true
	}
	return ids, nil
}

// ownKey is a member's key: one they own, or a team key (no user) of one of
// their teams. A personal key attributed to a team belongs to its user alone.
func ownKey(k store.VirtualKey, userID string, teams map[string]bool) bool {
	if k.UserID != nil {
		return *k.UserID == userID
	}
	return k.TeamID != nil && teams[*k.TeamID]
}

// orgKey loads a key and reports one in another org, or one a member does not
// own, as not found.
func (a *api) orgKey(ctx context.Context, st store.Store, id string) (store.VirtualKey, error) {
	k, err := st.GetVirtualKey(ctx, id)
	if err != nil {
		return store.VirtualKey{}, mapStoreError(opRead, err)
	}
	u := principalFrom(ctx).User
	if k.OrgID != u.OrgID {
		return store.VirtualKey{}, notFound()
	}
	if scoped(u) {
		teams, err := userTeamIDs(ctx, st)
		if err != nil {
			return store.VirtualKey{}, err
		}
		if !ownKey(k, u.ID, teams) {
			return store.VirtualKey{}, notFound()
		}
	}
	return k, nil
}

// checkOwners verifies that every referenced team, user and config exists in
// the actor's org. A missing or foreign one is invalid_reference.
func (a *api) checkOwners(ctx context.Context, st store.Store, teamID, userID, configID *string) error {
	orgID := principalFrom(ctx).User.OrgID
	ref := func(name string, err error, org string) error {
		switch {
		case errors.Is(err, store.ErrNotFound), err == nil && org != orgID:
			return invalidReference(name + " does not refer to an existing resource")
		case err != nil:
			return mapStoreError(opRead, err)
		}
		return nil
	}
	if teamID != nil {
		t, err := st.GetTeam(ctx, *teamID)
		if err := ref("team_id", err, t.OrgID); err != nil {
			return err
		}
	}
	if userID != nil {
		u, err := st.GetUser(ctx, *userID)
		if err := ref("user_id", err, u.OrgID); err != nil {
			return err
		}
	}
	if configID != nil {
		c, err := st.GetConfig(ctx, *configID)
		if err := ref("config_id", err, c.OrgID); err != nil {
			return err
		}
	}
	return nil
}

func checkKeyName(s string) error {
	if s == "" || !validLabel(s, maxKeyNameLen) {
		return badRequest("name must be 1-120 characters without control characters")
	}
	return nil
}

// checkMetadata validates key metadata: an object of strings within limits.
func checkMetadata(raw json.RawMessage) (json.RawMessage, error) {
	var kv map[string]string
	if err := json.Unmarshal(raw, &kv); err != nil || kv == nil {
		return nil, badRequest("metadata must be a JSON object of strings")
	}
	if len(kv) > maxMetadataKeys {
		return nil, badRequest("metadata may have at most 16 keys")
	}
	for k, v := range kv {
		if k == "" || len(k) > maxMetadataKey || len(v) > maxMetadataValue {
			return nil, badRequest("metadata keys must be 1-64 bytes and values at most 256 bytes")
		}
	}
	b, err := json.Marshal(kv)
	if err != nil {
		return nil, badRequest("metadata must be a JSON object of strings")
	}
	return b, nil
}

func (a *api) checkFuture(t time.Time) error {
	if !t.After(a.now()) {
		return badRequest("expires_at must be in the future")
	}
	return nil
}

func (a *api) listKeys(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := principalFrom(ctx).User
	items, err := a.st.ListVirtualKeys(ctx, u.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if scoped(u) {
		teams, err := userTeamIDs(ctx, a.st)
		if err != nil {
			return err
		}
		items = slices.DeleteFunc(items, func(k store.VirtualKey) bool { return !ownKey(k, u.ID, teams) })
	}
	// Filtered after member scoping, so it cannot widen what a caller sees.
	if team := r.URL.Query().Get("team_id"); team != "" {
		items = slices.DeleteFunc(items, func(k store.VirtualKey) bool { return k.TeamID == nil || *k.TeamID != team })
	}
	if sa := r.URL.Query().Get("service_account_id"); sa != "" {
		items = slices.DeleteFunc(items, func(k store.VirtualKey) bool { return k.ServiceAccountID == nil || *k.ServiceAccountID != sa })
	}
	shared, err := sharedByKey(ctx, a.st, u.OrgID)
	if err != nil {
		return err
	}
	complete, err := completeKeys(ctx, a.st, shared)
	if err != nil {
		return err
	}
	page, err := paginate(items, func(k store.VirtualKey) string { return k.ID }, r.URL.Query(),
		func(k store.VirtualKey) any {
			d := toKeyDTO(k, complete[k.ID])
			d.BudgetIDs = append(d.BudgetIDs, shared[k.ID].ids...)
			return d
		})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

// completeKeys returns the ids of the keys that state every limit, from one
// read of each table.
func completeKeys(ctx context.Context, st store.Store, shared map[string]keyShared) (map[string]bool, error) {
	budgets, err := st.ListBudgets(ctx)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	budgeted := map[string]bool{}
	for _, b := range budgets {
		if b.ScopeType == store.ScopeKey {
			budgeted[b.ScopeID] = true
		}
	}
	policies, err := st.ListPolicies(ctx)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	out := map[string]bool{}
	for _, p := range policies {
		if p.ScopeType == store.ScopeKey {
			out[p.ScopeID] = hasLimits(p.Body, budgeted[p.ScopeID] || shared[p.ScopeID].covers)
		}
	}
	return out, nil
}

func (a *api) getKey(w http.ResponseWriter, r *http.Request) error {
	k, err := a.orgKey(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	out, err := keyResponse(r.Context(), a.st, k)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

type keyCreateRequest struct {
	Name   string  `json:"name"`
	TeamID *string `json:"team_id"`
	UserID *string `json:"user_id"`
	// ServiceAccountID makes the key a service account's. Its team is the
	// account's, so team_id and user_id must be absent.
	ServiceAccountID *string         `json:"service_account_id"`
	ConfigID         *string         `json:"config_id"`
	Metadata         json.RawMessage `json:"metadata"`
	// PolicyID gives the key a limit policy. The limit fields must then be
	// absent.
	PolicyID *string `json:"policy_id"`
	// ExpiresAt must be present; null means the key never expires.
	ExpiresAt nullable[time.Time] `json:"expires_at"`
	limitsInput
}

// createKey makes a virtual key with its limits, all in one transaction. The response is the only place the plaintext
// key ever appears; the store gets the hash and display prefix only.
func (a *api) createKey(w http.ResponseWriter, r *http.Request) error {
	var req keyCreateRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkKeyName(req.Name); err != nil {
		return err
	}
	meta := json.RawMessage("{}")
	if len(req.Metadata) > 0 {
		var err error
		if meta, err = checkMetadata(req.Metadata); err != nil {
			return err
		}
	}
	var limits keyLimits
	if req.PolicyID == nil {
		var err error
		if limits, err = req.check(); err != nil {
			return err
		}
	} else if !req.empty() {
		return badRequest("a key with a policy_id takes no limits of its own")
	}
	if !req.ExpiresAt.Set {
		return badRequest("expires_at is required: null means the key never expires")
	}
	var expires time.Time
	if req.ExpiresAt.Value != nil {
		if err := a.checkFuture(*req.ExpiresAt.Value); err != nil {
			return err
		}
		expires = req.ExpiresAt.Value.UTC()
	}
	ctx := r.Context()
	actor := principalFrom(ctx).User
	if id := req.ServiceAccountID; id != nil {
		if req.TeamID != nil || req.UserID != nil {
			return badRequest("a service account key takes no team_id or user_id")
		}
		sa, err := a.st.GetServiceAccount(ctx, *id)
		switch {
		case errors.Is(err, store.ErrNotFound), err == nil && sa.OrgID != actor.OrgID:
			return invalidReference("service_account_id does not refer to an existing resource")
		case err != nil:
			return mapStoreError(opRead, err)
		}
		req.TeamID = &sa.TeamID
	}
	if req.TeamID == nil && req.UserID == nil {
		req.UserID = &actor.ID
	}
	if err := a.checkOwners(ctx, a.st, req.TeamID, req.UserID, req.ConfigID); err != nil {
		return err
	}
	gen, err := secrets.GenerateKey()
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	var k store.VirtualKey
	err = a.st.InTx(ctx, func(tx store.Store) error {
		var err error
		k, err = tx.CreateVirtualKey(ctx, store.VirtualKey{
			OrgID: actor.OrgID, Name: req.Name, KeyHash: gen.Hash, KeyPrefix: gen.Prefix,
			UserID: req.UserID, TeamID: req.TeamID, ConfigID: req.ConfigID, Metadata: meta, ExpiresAt: expires,
			ServiceAccountID: req.ServiceAccountID,
		})
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		if req.PolicyID == nil {
			return limits.save(ctx, tx, k.ID)
		}
		p, err := assignablePolicy(ctx, tx, *req.PolicyID)
		if err != nil {
			return err
		}
		k, err = setKeyPolicy(ctx, tx, k, p)
		return err
	})
	if err != nil {
		return err
	}
	out, err := keyResponse(ctx, a.st, k)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, keyCreatedDTO{keyDTO: out, Key: gen.Plaintext.Reveal()})
	return nil
}

type keyPatchRequest struct {
	Name      *string             `json:"name"`
	TeamID    nullable[string]    `json:"team_id"`
	UserID    nullable[string]    `json:"user_id"`
	ConfigID  nullable[string]    `json:"config_id"`
	Metadata  json.RawMessage     `json:"metadata"`
	Disabled  *bool               `json:"disabled"`
	ExpiresAt nullable[time.Time] `json:"expires_at"`
	// PolicyID gives the key another limit policy. null takes it off its
	// policy; the key keeps the limits it has, as its own.
	PolicyID nullable[string] `json:"policy_id"`
}

// updateKey changes a key's mutable fields. The hash and prefix are carried
// over from the stored row: UpdateVirtualKey overwrites them.
func (a *api) updateKey(w http.ResponseWriter, r *http.Request) error {
	var req keyPatchRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Name != nil {
		if err := checkKeyName(*req.Name); err != nil {
			return err
		}
	}
	if req.ExpiresAt.Set && req.ExpiresAt.Value != nil {
		if err := a.checkFuture(*req.ExpiresAt.Value); err != nil {
			return err
		}
	}
	var meta json.RawMessage
	if len(req.Metadata) > 0 {
		var err error
		if meta, err = checkMetadata(req.Metadata); err != nil {
			return err
		}
	}
	ctx := r.Context()
	var out keyDTO
	err := a.st.InTx(ctx, func(tx store.Store) error {
		cur, err := a.orgKey(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if cur.ServiceAccountID != nil && (req.TeamID.Set || req.UserID.Set) {
			return badRequest("a service account key has a fixed owner")
		}
		if req.Name != nil {
			cur.Name = *req.Name
		}
		if req.TeamID.Set {
			cur.TeamID = req.TeamID.Value
		}
		if req.UserID.Set {
			cur.UserID = req.UserID.Value
		}
		if req.ConfigID.Set {
			cur.ConfigID = req.ConfigID.Value
		}
		if meta != nil {
			cur.Metadata = meta
		}
		if req.Disabled != nil {
			cur.Disabled = *req.Disabled
		}
		if req.ExpiresAt.Set {
			cur.ExpiresAt = time.Time{}
			if req.ExpiresAt.Value != nil {
				cur.ExpiresAt = req.ExpiresAt.Value.UTC()
			}
		}
		if cur.TeamID == nil && cur.UserID == nil {
			return badRequest("a key needs a team_id or a user_id")
		}
		if err := a.checkOwners(ctx, tx, ptrIf(req.TeamID), ptrIf(req.UserID), ptrIf(req.ConfigID)); err != nil {
			return err
		}
		if req.PolicyID.Set && req.PolicyID.Value == nil {
			cur.PolicyID = nil
		}
		updated, err := tx.UpdateVirtualKey(ctx, cur)
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		if id := req.PolicyID.Value; id != nil && (updated.PolicyID == nil || *updated.PolicyID != *id) {
			p, err := assignablePolicy(ctx, tx, *id)
			if err != nil {
				return err
			}
			if updated, err = setKeyPolicy(ctx, tx, updated, p); err != nil {
				return err
			}
		}
		out, err = keyResponse(ctx, tx, updated)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// ptrIf returns the value a PATCH set, or nil when the field was absent or
// cleared: only newly set references need an existence check.
func ptrIf(n nullable[string]) *string {
	if n.Set {
		return n.Value
	}
	return nil
}

func (a *api) deleteKey(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteVirtualKey(ctx, k.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
