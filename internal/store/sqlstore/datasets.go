package sqlstore

import (
	"context"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// Datasets are not part of the config snapshot: no lock, no change signal.

func datasetFrom(r sqlcgen.Dataset) store.Dataset {
	return store.Dataset{ID: r.ID, OrgID: r.OrgID, TeamID: r.TeamID, Name: r.Name, CreatedBy: r.CreatedBy, CreatedAt: fromMS(r.CreatedAt)}
}

func datasetVersionFrom(r sqlcgen.DatasetVersion) store.DatasetVersion {
	return store.DatasetVersion{DatasetID: r.DatasetID, Number: int(r.Number), AuthorID: r.AuthorID,
		RowCount: int(r.RowCount), Bytes: int(r.ByteCount), Rows: r.SealedRows, CreatedAt: fromMS(r.CreatedAt)}
}

// CreateDataset implements store.Datasets.
func (s *Store) CreateDataset(ctx context.Context, d store.Dataset) (store.Dataset, error) {
	for field, v := range map[string]string{"org_id": d.OrgID, "team_id": d.TeamID, "name": d.Name, "created_by": d.CreatedBy} {
		if err := required(field, v); err != nil {
			return store.Dataset{}, err
		}
	}
	d.ID, d.CreatedAt = idOr(d.ID, store.PrefixDataset), s.now()
	err := s.write(ctx, "create dataset", false, func(q *sqlcgen.Queries) error {
		return q.CreateDataset(ctx, sqlcgen.CreateDatasetParams{ID: d.ID, OrgID: d.OrgID, TeamID: d.TeamID,
			Name: d.Name, CreatedBy: d.CreatedBy, CreatedAt: d.CreatedAt.UnixMilli()})
	})
	if err != nil {
		return store.Dataset{}, err
	}
	return d, nil
}

// GetDataset implements store.Datasets.
func (s *Store) GetDataset(ctx context.Context, id string) (store.Dataset, error) {
	row, err := s.r.GetDataset(ctx, id)
	return one(s.d, "get dataset", row, err, datasetFrom)
}

// ListDatasets implements store.Datasets.
func (s *Store) ListDatasets(ctx context.Context, orgID string) ([]store.Dataset, error) {
	rows, err := s.r.ListDatasets(ctx, orgID)
	return many(s.d, "list datasets", rows, err, datasetFrom)
}

// DeleteDataset implements store.Datasets.
func (s *Store) DeleteDataset(ctx context.Context, id string) error {
	n, err := s.jobRows(ctx, "delete dataset", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteDataset(ctx, id) })
	if err == nil && n == 0 {
		return store.ErrNotFound
	}
	return err
}

// CreateDatasetVersion implements store.Datasets.
func (s *Store) CreateDatasetVersion(ctx context.Context, v store.DatasetVersion) error {
	if err := required("rows", v.Rows); err != nil {
		return err
	}
	return s.write(ctx, "create dataset version", false, func(q *sqlcgen.Queries) error {
		return q.CreateDatasetVersion(ctx, sqlcgen.CreateDatasetVersionParams{DatasetID: v.DatasetID, Number: int64(v.Number),
			AuthorID: v.AuthorID, RowCount: int64(v.RowCount), ByteCount: int64(v.Bytes), SealedRows: v.Rows,
			CreatedAt: tsOr(v.CreatedAt, s.now())})
	})
}

// GetDatasetVersion implements store.Datasets.
func (s *Store) GetDatasetVersion(ctx context.Context, datasetID string, number int) (store.DatasetVersion, error) {
	row, err := s.r.GetDatasetVersion(ctx, sqlcgen.GetDatasetVersionParams{DatasetID: datasetID, Number: int64(number)})
	return one(s.d, "get dataset version", row, err, datasetVersionFrom)
}

// ListDatasetVersions implements store.Datasets.
func (s *Store) ListDatasetVersions(ctx context.Context, datasetID string) ([]store.DatasetVersion, error) {
	rows, err := s.r.ListDatasetVersions(ctx, datasetID)
	return many(s.d, "list dataset versions", rows, err, func(r sqlcgen.ListDatasetVersionsRow) store.DatasetVersion {
		return store.DatasetVersion{DatasetID: r.DatasetID, Number: int(r.Number), AuthorID: r.AuthorID,
			RowCount: int(r.RowCount), Bytes: int(r.ByteCount), CreatedAt: fromMS(r.CreatedAt)}
	})
}

// ListOrgDatasetVersions implements store.Datasets.
func (s *Store) ListOrgDatasetVersions(ctx context.Context, orgID string) ([]store.DatasetVersion, error) {
	rows, err := s.r.ListOrgDatasetVersions(ctx, orgID)
	return many(s.d, "list org dataset versions", rows, err, func(r sqlcgen.ListOrgDatasetVersionsRow) store.DatasetVersion {
		return store.DatasetVersion{DatasetID: r.DatasetID, Number: int(r.Number), AuthorID: r.AuthorID,
			RowCount: int(r.RowCount), Bytes: int(r.ByteCount), CreatedAt: fromMS(r.CreatedAt)}
	})
}

// ListAllDatasetVersions implements store.Datasets.
func (s *Store) ListAllDatasetVersions(ctx context.Context) ([]store.DatasetVersion, error) {
	rows, err := s.r.ListAllDatasetVersions(ctx)
	return many(s.d, "list all dataset versions", rows, err, datasetVersionFrom)
}

// SetDatasetVersionRows implements store.Datasets.
func (s *Store) SetDatasetVersionRows(ctx context.Context, datasetID string, number int, sealed string) error {
	n, err := s.jobRows(ctx, "set dataset rows", func(q *sqlcgen.Queries) (int64, error) {
		return q.SetDatasetVersionRows(ctx, sqlcgen.SetDatasetVersionRowsParams{DatasetID: datasetID, Number: int64(number), SealedRows: sealed})
	})
	if err == nil && n == 0 {
		return store.ErrNotFound
	}
	return err
}
