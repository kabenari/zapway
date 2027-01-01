package store

import (
	"context"
	"time"
)

// PrefixDataset starts a dataset id.
const PrefixDataset = "ds"

// Dataset is a team's set of benchmark rows (WI-76).
type Dataset struct {
	ID, OrgID, TeamID, Name, CreatedBy string
	CreatedAt                          time.Time
}

// DatasetVersion is one immutable content of a dataset. Rows is ciphertext and
// is empty in listings.
type DatasetVersion struct {
	DatasetID       string
	Number          int
	AuthorID        string
	RowCount, Bytes int
	Rows            string
	CreatedAt       time.Time
}

// Datasets keeps benchmark datasets. Writes emit no change signal.
type Datasets interface {
	CreateDataset(ctx context.Context, d Dataset) (Dataset, error)
	GetDataset(ctx context.Context, id string) (Dataset, error)
	ListDatasets(ctx context.Context, orgID string) ([]Dataset, error)
	// DeleteDataset removes the dataset with its versions and benchmarks.
	DeleteDataset(ctx context.Context, id string) error
	// CreateDatasetVersion fails with ErrConflict when the number is taken.
	CreateDatasetVersion(ctx context.Context, v DatasetVersion) error
	GetDatasetVersion(ctx context.Context, datasetID string, number int) (DatasetVersion, error)
	// ListDatasetVersions and ListOrgDatasetVersions leave Rows empty.
	ListDatasetVersions(ctx context.Context, datasetID string) ([]DatasetVersion, error)
	ListOrgDatasetVersions(ctx context.Context, orgID string) ([]DatasetVersion, error)
	// ListAllDatasetVersions and SetDatasetVersionRows serve key rotation.
	ListAllDatasetVersions(ctx context.Context) ([]DatasetVersion, error)
	SetDatasetVersionRows(ctx context.Context, datasetID string, number int, rows string) error
}
