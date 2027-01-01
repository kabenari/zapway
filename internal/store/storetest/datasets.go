package storetest

import (
	"testing"

	"github.com/zapway/zapway/internal/store"
)

func datasetStore(t *testing.T, e *env) {
	b := e.base()
	d := must(e.s.CreateDataset(e.ctx, store.Dataset{OrgID: b.org.ID, TeamID: b.team.ID, Name: "set", CreatedBy: b.user.ID}))
	_, err := e.s.CreateDataset(e.ctx, store.Dataset{OrgID: b.org.ID, TeamID: b.team.ID, Name: "set", CreatedBy: b.user.ID})
	wantErr(t, err, store.ErrConflict)
	v := store.DatasetVersion{DatasetID: d.ID, Number: 1, AuthorID: b.user.ID, RowCount: 2, Bytes: 9, Rows: "v1:sealed"}
	ok(e.s.CreateDatasetVersion(e.ctx, v))
	wantErr(t, e.s.CreateDatasetVersion(e.ctx, v), store.ErrConflict)
	eq(t, "rows", must(e.s.GetDatasetVersion(e.ctx, d.ID, 1)).Rows, "v1:sealed")
	eq(t, "listed rows", must(e.s.ListDatasetVersions(e.ctx, d.ID))[0].Rows, "")
	eq(t, "org versions", len(must(e.s.ListOrgDatasetVersions(e.ctx, b.org.ID))), 1)
	ok(e.s.SetDatasetVersionRows(e.ctx, d.ID, 1, "v2:sealed"))
	eq(t, "rewritten", must(e.s.ListAllDatasetVersions(e.ctx))[0].Rows, "v2:sealed")
	wantErr(t, e.s.DeleteTeam(e.ctx, b.team.ID), store.ErrReference)
	ok(e.s.DeleteDataset(e.ctx, d.ID))
	eq(t, "versions left", len(must(e.s.ListAllDatasetVersions(e.ctx))), 0)
	_, err = e.s.GetDataset(e.ctx, d.ID)
	wantErr(t, err, store.ErrNotFound)
	wantErr(t, e.s.DeleteDataset(e.ctx, d.ID), store.ErrNotFound)
}
