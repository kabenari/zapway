package provider_test

import (
	"go/build"
	"slices"
	"strings"
	"testing"
)

// TestPackageImportsNoStore enforces the hot-path rule: the provider contract
// and gwerr must not (transitively) reach the store, the snapshot or database/sql.
func TestPackageImportsNoStore(t *testing.T) {
	forbidden := []string{
		"database/sql",
		"github.com/zapway/zapway/internal/store",
		"github.com/zapway/zapway/internal/snapshot",
		"github.com/zapway/zapway/ee",
	}
	for _, root := range []string{
		"github.com/zapway/zapway/pkg/provider",
		"github.com/zapway/zapway/pkg/gwerr",
	} {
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
			imports := slices.Clone(pkg.Imports) // non-test imports only
			for _, imp := range imports {
				walk(imp, pkg.Dir)
			}
		}
		walk(root, ".")
	}
}
