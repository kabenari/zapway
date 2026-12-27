package admin_test

import (
	"testing"

	"github.com/zapway/zapway/internal/store"
)

func TestModelWatchEndpoint(t *testing.T) {
	f := newFx(t)
	p, err := f.st.CreateProvider(t.Context(), store.Provider{OrgID: f.orgID, Slug: "oa", Type: "openai", Name: "oa", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if _, err := f.st.CreateModel(t.Context(), store.Model{ProviderID: p.ID, Name: name, UpstreamID: "gpt", Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	r := f.do("PUT", apiBase+"/model-watch/feed", map[string]any{"enabled": true})
	f.must(r, 200)
	var out struct {
		Enabled bool `json:"enabled"`
		Feed    struct {
			Enabled bool `json:"enabled"`
		} `json:"feed"`
		Problems []struct {
			Kind   string   `json:"kind"`
			Models []string `json:"models"`
		} `json:"problems"`
		Providers []struct {
			Provider string `json:"provider"`
		} `json:"providers"`
	}
	r = f.do("GET", apiBase+"/model-watch", nil)
	f.must(r, 200)
	r.JSON(t, &out)
	if !out.Feed.Enabled || out.Enabled || len(out.Problems) != 1 || out.Problems[0].Kind != "duplicate" ||
		len(out.Problems[0].Models) != 2 || len(out.Providers) != 1 {
		t.Fatalf("model watch = %+v", out)
	}
	f.must(f.do("PUT", apiBase+"/model-watch/feed", map[string]any{}), 400)
}
