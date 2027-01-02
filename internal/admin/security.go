package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/zapway/zapway/internal/security"
	"github.com/zapway/zapway/internal/store"
)

// SecurityChecks reports on the background security checks.
// *security.Worker implements it.
type SecurityChecks interface {
	// LastScan is when the last complete scan started; zero before the first.
	LastScan() time.Time
	// ComponentCount is how many parts of the gateway are matched against
	// advisories.
	ComponentCount() int
}

const maxListedFindings = 1000

type findingDTO struct {
	ID          string          `json:"id"`
	Kind        string          `json:"kind"`
	Severity    string          `json:"severity"`
	SubjectType string          `json:"subject_type"`
	SubjectID   string          `json:"subject_id"`
	Title       string          `json:"title"`
	Detail      json.RawMessage `json:"detail"`
	Status      string          `json:"status"`
	FirstSeen   time.Time       `json:"first_seen"`
	LastSeen    time.Time       `json:"last_seen"`
}

type findingListDTO struct {
	Data []findingDTO `json:"data"`
	// ChecksEnabled is false when this deployment runs no security checks.
	ChecksEnabled bool       `json:"checks_enabled"`
	LastScan      *time.Time `json:"last_scan"`
}

func toFindingDTO(f store.SecurityFinding) findingDTO {
	return findingDTO{ID: f.ID, Kind: f.Kind, Severity: string(f.Severity), SubjectType: f.SubjectType, SubjectID: f.SubjectID,
		Title: f.Title, Detail: orRaw(f.Detail, "{}"), Status: string(f.Status), FirstSeen: f.FirstSeen.UTC(), LastSeen: f.LastSeen.UTC()}
}

// listSecurityFindings lists the org's findings, last seen first: the open ones
// unless status says otherwise.
func (a *api) listSecurityFindings(w http.ResponseWriter, r *http.Request) error {
	status := store.FindingStatus(r.URL.Query().Get("status"))
	switch {
	case status == "":
		status = store.FindingOpen
	case status == "all":
		status = ""
	case !status.Valid():
		return badRequest("status must be open, resolved, dismissed or all")
	}
	found, err := a.st.ListSecurityFindings(r.Context(), principalFrom(r.Context()).User.OrgID, status, maxListedFindings)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	out := findingListDTO{Data: make([]findingDTO, len(found)), ChecksEnabled: a.securityOn(r.Context())}
	for i, f := range found {
		out.Data[i] = toFindingDTO(f)
	}
	if a.security != nil {
		if t := a.security.LastScan(); !t.IsZero() {
			out.LastScan = &t
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// updateSecurityFinding dismisses a finding or opens it again.
func (a *api) updateSecurityFinding(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Status string `json:"status"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	status := store.FindingStatus(req.Status)
	if status != store.FindingOpen && status != store.FindingDismissed {
		return badRequest("status must be open or dismissed")
	}
	orgID, id := principalFrom(r.Context()).User.OrgID, r.PathValue("id")
	if err := a.st.SetSecurityFindingStatus(r.Context(), orgID, id, status); err != nil {
		return mapStoreError(opWrite, err)
	}
	f, err := a.st.GetSecurityFinding(r.Context(), orgID, id)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	writeJSON(w, http.StatusOK, toFindingDTO(f))
	return nil
}

type advisorySourceDTO struct {
	Source string `json:"source"`
	// FetchedAt is when the copy in use was downloaded; null if never.
	FetchedAt   *time.Time `json:"fetched_at"`
	AttemptedAt *time.Time `json:"attempted_at"`
	Error       string     `json:"error"`
}

type advisoriesDTO struct {
	Enabled    bool                `json:"enabled"`
	Components int                 `json:"components"`
	Sources    []advisorySourceDTO `json:"sources"`
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func (a *api) advisories(ctx context.Context) (advisoriesDTO, error) {
	out := advisoriesDTO{Sources: []advisorySourceDTO{}}
	if a.security != nil {
		out.Components = a.security.ComponentCount()
	}
	allowed, err := a.st.GetSetting(ctx, security.SettingAdvisoryDownloads)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return out, mapStoreError(opRead, err)
	}
	out.Enabled = allowed == "on"
	feeds, err := a.st.ListAdvisoryFeeds(ctx)
	if err != nil {
		return out, mapStoreError(opRead, err)
	}
	for _, f := range feeds {
		out.Sources = append(out.Sources, advisorySourceDTO{Source: f.Source, FetchedAt: timeOrNil(f.FetchedAt),
			AttemptedAt: timeOrNil(f.AttemptedAt), Error: f.Error})
	}
	return out, nil
}

// getAdvisories says whether advisory downloads are allowed and how old the
// copies are.
func (a *api) getAdvisories(w http.ResponseWriter, r *http.Request) error {
	out, err := a.advisories(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// putAdvisories allows or stops the advisory downloads, for the whole gateway.
func (a *api) putAdvisories(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Enabled == nil {
		return badRequest("enabled is required")
	}
	value := "off"
	if *req.Enabled {
		value = "on"
	}
	if err := a.st.SetSetting(r.Context(), security.SettingAdvisoryDownloads, value); err != nil {
		return mapStoreError(opWrite, err)
	}
	return a.getAdvisories(w, r)
}
