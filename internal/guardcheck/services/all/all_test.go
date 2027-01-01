package all_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/guardcheck"
	_ "github.com/zapway/zapway/internal/guardcheck/services/all"
)

// TestEveryServiceIsWired: each folder is imported by all.go, registers the
// kind it is named after, and runs the shared suite over written-down fixtures.
func TestEveryServiceIsWired(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "all.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	var imported []string
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		imported = append(imported, path[strings.LastIndex(path, "/")+1:])
	}
	entries, err := os.ReadDir("..")
	if err != nil {
		t.Fatal(err)
	}
	var folders []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != "all" {
			folders = append(folders, e.Name())
		}
	}
	slices.Sort(imported)
	if !slices.Equal(folders, imported) {
		t.Fatalf("folders %v, all.go imports %v", folders, imported)
	}
	for _, id := range folders {
		k, ok := guardcheck.Lookup(id)
		if !ok || !k.Outside || k.Docs == "" || k.Does == "" || k.Misses == "" {
			t.Errorf("%s: kind = %+v, want a registered outside service with its texts", id, k)
		}
		test, err := fs.ReadFile(os.DirFS(".."), id+"/"+id+"_test.go")
		if err != nil || !strings.Contains(string(test), "servicetest.Run(t, id") {
			t.Errorf("%s: its test does not run the shared suite (%v)", id, err)
		}
		for _, name := range []string{"suite.json", "PROVENANCE.md"} {
			if _, err := os.Stat("../" + id + "/testdata/" + name); err != nil {
				t.Errorf("%s: %v", id, err)
			}
		}
	}
}
