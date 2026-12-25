package release

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckTag(t *testing.T) {
	log := filepath.Join(t.TempDir(), "CHANGELOG.md")
	body := "# Changelog\n\n## [0.2.0]\n\n## [0.1.0] - 2026-01-02\n\n- first\n\n## 0.0.9\n\n- older\n"
	if err := os.WriteFile(log, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for tag, ok := range map[string]bool{
		"v0.1.0": true, "v0.1.0-rc.1": true, "v0.0.9": true,
		"0.1.0": false, "v1": false, "v0.1": false, "v0.1.0-rc": false, "v0.1.0-rc.0": false,
		"v0.1.0-beta.1": false, "v01.1.0": false, "v0.1.0; true": false,
		"v0.2.0": false, // empty section
		"v0.3.0": false, // no section
		"v0.1.1": false,
	} {
		t.Run(tag, func(t *testing.T) {
			out, err := exec.CommandContext(t.Context(), "bash", "check-tag.sh", tag, log).Output() //nolint:gosec // fixed script, test input
			if (err == nil) != ok {
				t.Fatalf("err = %v, want success %v", err, ok)
			}
			if tag == "v0.1.0-rc.1" && (!strings.Contains(string(out), "- first") || strings.Contains(string(out), "older")) {
				t.Errorf("notes = %q, want only the 0.1.0 section", out)
			}
		})
	}
}

// The repository's own changelog must be ready for the first tags.
func TestChangelogHasFirstRelease(t *testing.T) {
	for _, tag := range []string{"v0.1.0-rc.1", "v0.1.0"} {
		if out, err := exec.CommandContext(t.Context(), "bash", "check-tag.sh", tag, "../../CHANGELOG.md").CombinedOutput(); err != nil { //nolint:gosec // fixed arguments
			t.Errorf("%s: %v\n%s", tag, err, out)
		}
	}
}
