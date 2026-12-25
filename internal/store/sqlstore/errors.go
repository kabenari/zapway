package sqlstore

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/zapway/zapway/internal/store"
)

// dialect adds the shared error mapping to a Dialect.
type dialect struct{ Dialect }

// mapErr turns a driver or database/sql error into a store sentinel, keeping
// the original error in the chain. Callers outside the store match the
// sentinels with errors.Is and never on messages.
func (d dialect) mapErr(op string, err error) error {
	if err == nil {
		return nil
	}
	for _, sentinel := range []error{store.ErrNotFound, store.ErrConflict, store.ErrReference, store.ErrInvalid} {
		if errors.Is(err, sentinel) {
			return fmt.Errorf("%s: %w", op, err)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s: %w (%w)", op, store.ErrNotFound, err)
	}
	if sentinel := d.Classify(err); sentinel != nil {
		return fmt.Errorf("%s: %w (%w)", op, sentinel, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}
