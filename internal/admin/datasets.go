package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/datasets"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/store"
)

// Benchmark datasets (WI-76). Rows are prompt text: they are stored encrypted,
// read by administrators and members of the owning team only, and never put in
// a log or an audit event. Only what a person uploads or types gets in.

const (
	maxDatasetVersions = 50
	maxDatasetsPerTeam = 100
	// maxDatasetUpload holds 1 MiB of text with its JSON and CSV overhead.
	maxDatasetUpload = 3 << 20

	formatRows = "rows"
)

const codeInvalidDataset = "invalid_dataset"

type datasetVersionDTO struct {
	Number    int       `json:"number"`
	AuthorID  string    `json:"author_id"`
	RowCount  int       `json:"row_count"`
	Bytes     int       `json:"bytes"`
	CreatedAt time.Time `json:"created_at"`
}

type datasetDTO struct {
	ID        string              `json:"id"`
	TeamID    string              `json:"team_id"`
	Name      string              `json:"name"`
	CreatedBy string              `json:"created_by"`
	CreatedAt time.Time           `json:"created_at"`
	Versions  []datasetVersionDTO `json:"versions"`
}

type datasetRowsDTO struct {
	DatasetID string         `json:"dataset_id"`
	Version   int            `json:"version"`
	Rows      []datasets.Row `json:"rows"`
}

// datasetInput is how rows arrive: a file's content, or rows typed by hand.
type datasetInput struct {
	Format  string         `json:"format"`
	Content string         `json:"content"`
	Rows    []datasets.Row `json:"rows"`
}

func (in datasetInput) read() ([]datasets.Row, int, error) {
	var (
		rows []datasets.Row
		n    int
		err  error
	)
	if in.Format == formatRows {
		rows, n, err = datasets.Check(in.Rows)
	} else {
		rows, n, err = datasets.Parse(in.Format, in.Content)
	}
	if err != nil {
		return nil, 0, apiError{Status: http.StatusBadRequest, Code: codeInvalidDataset, Message: err.Error()}
	}
	return rows, n, nil
}

func toDatasetDTO(d store.Dataset, versions []store.DatasetVersion) datasetDTO {
	out := datasetDTO{ID: d.ID, TeamID: d.TeamID, Name: d.Name, CreatedBy: d.CreatedBy, CreatedAt: d.CreatedAt, Versions: []datasetVersionDTO{}}
	for _, v := range versions {
		out.Versions = append(out.Versions, datasetVersionDTO{Number: v.Number, AuthorID: v.AuthorID,
			RowCount: v.RowCount, Bytes: v.Bytes, CreatedAt: v.CreatedAt})
	}
	return out
}

// readableTeams returns the teams whose datasets the caller may read; all is
// true for an administrator.
func readableTeams(ctx context.Context, st store.Store) (ids map[string]bool, all bool, err error) {
	if principalFrom(ctx).User.Role == store.RoleAdmin {
		return nil, true, nil
	}
	ids, err = userTeamIDs(ctx, st)
	return ids, false, err
}

// orgDataset loads a dataset and reports one the caller may not read as not
// found.
func (a *api) orgDataset(ctx context.Context, st store.Store, id string) (store.Dataset, error) {
	d, err := st.GetDataset(ctx, id)
	if err != nil {
		return store.Dataset{}, mapStoreError(opRead, err)
	}
	mine, all, err := readableTeams(ctx, st)
	if err != nil {
		return store.Dataset{}, err
	}
	if d.OrgID != principalFrom(ctx).User.OrgID || (!all && !mine[d.TeamID]) {
		return store.Dataset{}, notFound()
	}
	return d, nil
}

// mayKeepRows refuses to store rows without the master key, or where the
// organisation or the team keeps no data.
func (a *api) mayKeepRows(ctx context.Context, st store.Store, orgID, teamID string) error {
	if a.cipher == nil {
		return masterKeyMissing()
	}
	for scope, id := range map[store.ScopeType]string{store.ScopeOrg: orgID, store.ScopeTeam: teamID} {
		p, err := st.GetPolicy(ctx, scope, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return mapStoreError(opRead, err)
		}
		body, err := policy.Parse(p.Body)
		if err != nil {
			return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
		}
		if body.ZeroRetention != nil && *body.ZeroRetention {
			return apiError{Status: http.StatusForbidden, Code: "zero_retention", Message: "this team keeps no data, so it cannot store a dataset"}
		}
	}
	return nil
}

func masterKeyMissing() apiError {
	return apiError{Status: http.StatusConflict, Code: codeMasterKeyMissing, Message: "set GW_MASTER_KEY to store datasets and benchmarks"}
}

func (a *api) addDatasetVersion(ctx context.Context, tx store.Store, datasetID string, number int, rows []datasets.Row, size int) error {
	b, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	sealed, err := a.cipher.Seal(b, datasets.Label(datasetID, number))
	if err != nil {
		return fmt.Errorf("seal dataset: %w", err)
	}
	err = tx.CreateDatasetVersion(ctx, store.DatasetVersion{DatasetID: datasetID, Number: number,
		AuthorID: principalFrom(ctx).User.ID, RowCount: len(rows), Bytes: size, Rows: sealed, CreatedAt: a.now()})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	return nil
}

// datasetRows decrypts one version.
func (a *api) datasetRows(ctx context.Context, datasetID string, number int) ([]datasets.Row, error) {
	if a.cipher == nil {
		return nil, masterKeyMissing()
	}
	v, err := a.st.GetDatasetVersion(ctx, datasetID, number)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	return datasets.Open(a.cipher, v.Rows, datasets.Label(datasetID, number))
}

func (a *api) listDatasets(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	orgID := principalFrom(ctx).User.OrgID
	all, err := a.st.ListDatasets(ctx, orgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	versions, err := a.st.ListOrgDatasetVersions(ctx, orgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	mine, every, err := readableTeams(ctx, a.st)
	if err != nil {
		return err
	}
	items := []datasetDTO{}
	for _, d := range all {
		if every || mine[d.TeamID] {
			own := slices.DeleteFunc(slices.Clone(versions), func(v store.DatasetVersion) bool { return v.DatasetID != d.ID })
			items = append(items, toDatasetDTO(d, own))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": items})
	return nil
}

func (a *api) writeDataset(w http.ResponseWriter, ctx context.Context, status int, d store.Dataset) error {
	versions, err := a.st.ListDatasetVersions(ctx, d.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	writeJSON(w, status, toDatasetDTO(d, versions))
	return nil
}

func (a *api) getDataset(w http.ResponseWriter, r *http.Request) error {
	d, err := a.orgDataset(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.writeDataset(w, r.Context(), http.StatusOK, d)
}

func versionNumber(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, notFound()
	}
	return n, nil
}

func (a *api) getDatasetRows(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	d, err := a.orgDataset(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	n, err := versionNumber(r.PathValue("version"))
	if err != nil {
		return err
	}
	rows, err := a.datasetRows(ctx, d.ID, n)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, datasetRowsDTO{DatasetID: d.ID, Version: n, Rows: rows})
	return nil
}

func (a *api) createDataset(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		TeamID string `json:"team_id"`
		Name   string `json:"name"`
		datasetInput
	}
	if err := decodeJSON(w, r, maxDatasetUpload, &req); err != nil {
		return err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || !validLabel(name, 100) {
		return badRequest("name must be 1 to 100 characters")
	}
	if req.TeamID == "" {
		return badRequest("team_id is required")
	}
	rows, size, err := req.read()
	if err != nil {
		return err
	}
	ctx := r.Context()
	u := principalFrom(ctx).User
	var d store.Dataset
	err = a.st.InTx(ctx, func(tx store.Store) error {
		team, err := a.orgTeam(ctx, tx, req.TeamID)
		if err != nil {
			return err
		}
		if err := a.mayKeepRows(ctx, tx, u.OrgID, team.ID); err != nil {
			return err
		}
		all, err := tx.ListDatasets(ctx, u.OrgID)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		own := 0
		for _, o := range all {
			if o.TeamID == team.ID {
				own++
			}
		}
		if own >= maxDatasetsPerTeam {
			return badRequest("a team holds at most 100 datasets")
		}
		if d, err = tx.CreateDataset(ctx, store.Dataset{OrgID: u.OrgID, TeamID: team.ID, Name: name, CreatedBy: u.ID}); err != nil {
			return mapStoreError(opWrite, err)
		}
		return a.addDatasetVersion(ctx, tx, d.ID, 1, rows, size)
	})
	if err != nil {
		return err
	}
	return a.writeDataset(w, ctx, http.StatusCreated, d)
}

func (a *api) createDatasetVersion(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		BaseVersion int `json:"base_version"`
		datasetInput
	}
	if err := decodeJSON(w, r, maxDatasetUpload, &req); err != nil {
		return err
	}
	rows, size, err := req.read()
	if err != nil {
		return err
	}
	ctx := r.Context()
	var d store.Dataset
	err = a.st.InTx(ctx, func(tx store.Store) error {
		var err error
		if d, err = a.orgDataset(ctx, tx, r.PathValue("id")); err != nil {
			return err
		}
		if err := a.mayKeepRows(ctx, tx, d.OrgID, d.TeamID); err != nil {
			return err
		}
		versions, err := tx.ListDatasetVersions(ctx, d.ID)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		latest := 0
		if len(versions) > 0 {
			latest = versions[len(versions)-1].Number
		}
		if req.BaseVersion != latest {
			return apiError{Status: http.StatusConflict, Code: "dataset_changed",
				Message: "the dataset has a newer version; load it and edit that one"}
		}
		if len(versions) >= maxDatasetVersions {
			return badRequest("a dataset holds at most 50 versions")
		}
		return a.addDatasetVersion(ctx, tx, d.ID, latest+1, rows, size)
	})
	if err != nil {
		return err
	}
	return a.writeDataset(w, ctx, http.StatusCreated, d)
}

func (a *api) deleteDataset(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	d, err := a.orgDataset(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteDataset(ctx, d.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
