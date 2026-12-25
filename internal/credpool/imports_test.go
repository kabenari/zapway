package credpool_test

import (
	"go/build"
	"slices"
	"strings"
	"testing"
)

// TestPackageImportsNoStore enforces the hot-path and layering rules: the pool
// must not (transitively) reach the store, the snapshot, the router, the data
// plane, database/sql or enterprise code.
func TestPackageImportsNoStore(t *testing.T) {
	forbidden := []string{
		"database/sql",
		"github.com/zapway/zapway/internal/store",
		"github.com/zapway/zapway/internal/snapshot",
		"github.com/zapway/zapway/internal/router",
		"github.com/zapway/zapway/internal/dataplane",
		"github.com/zapway/zapway/internal/admin",
		"github.com/zapway/zapway/ee",
	}
	const root = "github.com/zapway/zapway/internal/credpool"
	seen := map[string]bool{}
	var walk func(path, dir string)
	walk = func(path, dir string) {
		if seen[path] {
			return
		}
		seen[path] = true
		for _, f := range forbidden {
			if path == f || strings.HasPrefix(path, f+"/") {
				t.Errorf("%s depends on %s", root, path)
			}
		}
		if !strings.HasPrefix(path, "github.com/zapway/zapway/") {
			return // only walk our own packages
		}
		pkg, err := build.Import(path, dir, 0)
		if err != nil {
			t.Fatalf("import %s: %v", path, err)
		}
		for _, imp := range slices.Clone(pkg.Imports) { // non-test imports only
			walk(imp, pkg.Dir)
		}
	}
	walk(root, ".")
}
