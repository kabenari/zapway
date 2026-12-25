package admin

import (
	"context"
	"errors"
	"net/http"

	"github.com/zapway/zapway/internal/store"
)

const teamSlugHint = "slug must be 1-63 characters of a-z, 0-9, '.', '_' or '-', start with a letter or digit, and contain no '/'"

// orgTeam loads a team and reports one in another org, or one a member is not
// in, as not found.
func (a *api) orgTeam(ctx context.Context, st store.Store, id string) (store.Team, error) {
	t, err := st.GetTeam(ctx, id)
	if err != nil {
		return store.Team{}, mapStoreError(opRead, err)
	}
	u := principalFrom(ctx).User
	if t.OrgID != u.OrgID {
		return store.Team{}, notFound()
	}
	if scoped(u) {
		mine, err := userTeamIDs(ctx, st)
		if err != nil {
			return store.Team{}, err
		}
		if !mine[t.ID] {
			return store.Team{}, notFound()
		}
	}
	return t, nil
}

func checkTeam(slug, name string) error {
	if store.ValidateSlug(slug) != nil {
		return badRequest(teamSlugHint)
	}
	return checkUserName(name)
}

func (a *api) listTeams(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := principalFrom(ctx).User
	var (
		items []store.Team
		err   error
	)
	if scoped(u) {
		items, err = a.st.ListUserTeams(ctx, u.ID)
	} else {
		items, err = a.st.ListTeams(ctx, u.OrgID)
	}
	if err != nil {
		return mapStoreError(opRead, err)
	}
	page, err := paginate(items, func(t store.Team) string { return t.ID }, r.URL.Query(),
		func(t store.Team) any { return toTeamDTO(t) })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (a *api) getTeam(w http.ResponseWriter, r *http.Request) error {
	t, err := a.orgTeam(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toTeamDTO(t))
	return nil
}

type teamCreateRequest struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

func (a *api) createTeam(w http.ResponseWriter, r *http.Request) error {
	var req teamCreateRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Name == "" {
		req.Name = req.Slug
	}
	if err := checkTeam(req.Slug, req.Name); err != nil {
		return err
	}
	ctx := r.Context()
	t, err := a.st.CreateTeam(ctx, store.Team{OrgID: principalFrom(ctx).User.OrgID, Slug: req.Slug, Name: req.Name})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, toTeamDTO(t))
	return nil
}

type teamPatchRequest struct {
	Slug *string `json:"slug"`
	Name *string `json:"name"`
}

func (a *api) updateTeam(w http.ResponseWriter, r *http.Request) error {
	var req teamPatchRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	ctx := r.Context()
	var out store.Team
	err := a.st.InTx(ctx, func(tx store.Store) error {
		cur, err := a.orgTeam(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if req.Slug != nil {
			cur.Slug = *req.Slug
		}
		if req.Name != nil {
			cur.Name = *req.Name
		}
		if err := checkTeam(cur.Slug, cur.Name); err != nil {
			return err
		}
		if out, err = tx.UpdateTeam(ctx, cur); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toTeamDTO(out))
	return nil
}

// deleteTeam removes a team and its memberships. A team that still owns keys
// cannot be deleted.
func (a *api) deleteTeam(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	t, err := a.orgTeam(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteTeam(ctx, t.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *api) listTeamMembers(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	t, err := a.orgTeam(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	members, err := a.st.ListTeamMembers(ctx, t.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	page, err := paginate(members, func(m store.TeamMember) string { return m.UserID }, r.URL.Query(),
		func(m store.TeamMember) any { return m })
	if err != nil {
		return err
	}
	for i, it := range page.Data {
		m, _ := it.(store.TeamMember)
		u, err := a.st.GetUser(ctx, m.UserID)
		if errors.Is(err, store.ErrNotFound) {
			u = store.User{ID: m.UserID} // deleted since the list was read
		} else if err != nil {
			return mapStoreError(opRead, err)
		}
		page.Data[i] = teamMemberDTO{UserID: m.UserID, Email: u.Email, Name: u.Name, CreatedAt: m.CreatedAt.UTC()}
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

type teamMemberAddRequest struct {
	UserID string `json:"user_id"`
}

func (a *api) addTeamMember(w http.ResponseWriter, r *http.Request) error {
	var req teamMemberAddRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	ctx := r.Context()
	t, err := a.orgTeam(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.checkOwners(ctx, a.st, nil, &req.UserID, nil); err != nil {
		return err
	}
	u, err := a.st.GetUser(ctx, req.UserID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	m, err := a.st.AddTeamMember(ctx, store.TeamMember{TeamID: t.ID, UserID: u.ID})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, teamMemberDTO{UserID: u.ID, Email: u.Email, Name: u.Name, CreatedAt: m.CreatedAt.UTC()})
	return nil
}

func (a *api) removeTeamMember(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	t, err := a.orgTeam(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.RemoveTeamMember(ctx, t.ID, r.PathValue("user_id")); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
