package security

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store/sqlite"
)

func TestSwitchedOffScansNothing(t *testing.T) {
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var on atomic.Bool
	asked := make(chan struct{})
	w := New(Options{Store: st, Snapshots: snapshot.NewHolder(), Interval: time.Millisecond,
		Enabled: func(context.Context) bool {
			select {
			case asked <- struct{}{}:
			default:
			}
			return on.Load()
		}})
	w.Start(t.Context())
	defer w.Stop()
	<-asked
	<-asked
	if !w.LastScan().IsZero() {
		t.Fatal("scanned while switched off")
	}
	on.Store(true)
	// Each later question follows a run, so this sees the first scan.
	deadline := time.After(10 * time.Second)
	for w.LastScan().IsZero() {
		select {
		case <-asked:
		case <-deadline:
			t.Fatal("turning the checks on did nothing")
		}
	}
}
