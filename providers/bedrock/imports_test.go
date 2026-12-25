package bedrock

import (
	"os/exec"
	"strings"
	"testing"
)

// TestPackageImportsNoStore enforces the hot-path rule: an adapter never
// reaches the database, the config snapshot or enterprise code, directly or
// transitively.
func TestPackageImportsNoStore(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	banned := []string{
		"database/sql",
		"github.com/zapway/zapway/internal/store",
		"github.com/zapway/zapway/internal/snapshot",
		"github.com/zapway/zapway/ee",
	}
	for dep := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		for _, b := range banned {
			if dep == b || strings.HasPrefix(dep, b+"/") {
				t.Errorf("providers/bedrock depends on %s", dep)
			}
		}
	}
}
