//go:build unix

package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestOpenKeepsFilesPrivate is not parallel: the umask is process wide.
func TestOpenKeepsFilesPrivate(t *testing.T) {
	old := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(old) })

	path := filepath.Join(t.TempDir(), "gw.db")
	files := []string{path, path + "-wal", path + "-shm"}
	check := func(t *testing.T) {
		t.Helper()
		for _, f := range files {
			info, err := os.Stat(f)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != 0o600 {
				t.Errorf("%s: mode %04o, want 0600", filepath.Base(f), got)
			}
		}
	}
	open := func(t *testing.T) *Store {
		t.Helper()
		s, err := Open(context.Background(), Options{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}

	open(t)
	check(t)

	// The first store stays open, so WAL and SHM exist when the files of an
	// older install are tightened.
	for _, f := range files {
		if err := os.Chmod(f, 0o644); err != nil { //nolint:gosec // loosened on purpose
			t.Fatal(err)
		}
	}
	open(t)
	check(t)
}
