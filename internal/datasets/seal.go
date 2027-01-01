package datasets

import (
	"encoding/json"
	"fmt"

	"github.com/zapway/zapway/internal/secrets"
)

// Open decrypts the sealed rows of one version. label is the one they were
// sealed with.
func Open(c *secrets.Cipher, sealed, label string) ([]Row, error) {
	b, err := c.Open(sealed, label)
	if err != nil {
		return nil, fmt.Errorf("dataset rows: %w", err)
	}
	var rows []Row
	if err := json.Unmarshal(b, &rows); err != nil {
		return nil, fmt.Errorf("dataset rows do not decode")
	}
	return rows, nil
}

// Label binds sealed rows to their dataset and version.
func Label(datasetID string, version int) string {
	return fmt.Sprintf("dataset:%s:%d", datasetID, version)
}
