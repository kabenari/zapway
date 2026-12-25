package azure_test

import (
	"go/build"
	"slices"
	"strings"
	"testing"
)

// TestPackageImportsNoStore enforces the hot-path rule: the Azure wrapper and
// both Azure providers must not (transitively) reach the store, the snapshot,
// ee/ or database/sql.
func TestPackageImportsNoStore(t *testing.T) {
	forbidden := []string{
		"database/sql",
		"github.com/zapway/zapway/internal/store",
		"github.com/zapway/zapway/internal/snapshot",
		"github.com/zapway/zapway/ee",
	}
	roots := []string{
		"github.com/zapway/zapway/providers/internal/azure",
		"github.com/zapway/zapway/providers/azureopenai",
		"github.com/zapway/zapway/providers/azurefoundry",
	}
	for _, root := range roots {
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
				return
			}
			pkg, err := build.Import(path, dir, 0)
			if err != nil {
				t.Fatalf("import %s: %v", path, err)
			}
			for _, imp := range slices.Clone(pkg.Imports) {
				walk(imp, pkg.Dir)
			}
		}
		walk(root, ".")
	}
}
