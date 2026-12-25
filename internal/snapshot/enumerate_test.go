package snapshot

import (
	"slices"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func modelSlugs(refs []ModelRef) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.Slug
	}
	return out
}

func TestOrgModelsSortedAndOrgScoped(t *testing.T) {
	s := mustBuild(t, newFakeSource(baseData()), nil)

	tests := []struct {
		name string
		org  string
		want []string
	}{
		{"org 1 sees its own models sorted by slug", "org_1", []string{"huggingface/meta-llama/Llama-3.1-8B", "openai/gpt-5"}},
		{"org 2 sees only its own", "org_2", []string{"openai/gpt-5"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := modelSlugs(s.OrgModels(tt.org)); !slices.Equal(got, tt.want) {
				t.Errorf("OrgModels(%q) = %v, want %v", tt.org, got, tt.want)
			}
		})
	}
	refs := s.OrgModels("org_2")
	if refs[0].Model.ID != "mdl_other" || refs[0].Provider.ID != "prov_other" {
		t.Errorf("org_2 ref rows = %s/%s", refs[0].Model.ID, refs[0].Provider.ID)
	}
}

func TestOrgModelsOmitsDisabledModelsAndProviders(t *testing.T) {
	s := mustBuild(t, newFakeSource(baseData()), nil)
	for _, ref := range s.OrgModels("org_1") {
		switch ref.Slug {
		case "openai/gpt-off", "off/gpt-x":
			t.Errorf("disabled entry %q listed", ref.Slug)
		}
	}
}

func TestOrgModelsNestedSlug(t *testing.T) {
	s := mustBuild(t, newFakeSource(baseData()), nil)
	found := false
	for _, ref := range s.OrgModels("org_1") {
		if ref.Slug == "huggingface/meta-llama/Llama-3.1-8B" {
			found = true
			if _, _, ok := s.Model("org_1", ref.Slug); !ok {
				t.Errorf("listed slug %q does not resolve", ref.Slug)
			}
		}
	}
	if !found {
		t.Fatalf("nested slug missing from %v", modelSlugs(s.OrgModels("org_1")))
	}
}

func TestOrgAliasesSortedAndDropsDanglingConfig(t *testing.T) {
	d := baseData()
	d.aliases = []store.Alias{
		{ID: "als_z", OrgID: "org_1", Name: "zeta", ConfigID: "cfg_1"},
		{ID: "als_a", OrgID: "org_1", Name: "alpha", ConfigID: "cfg_1", CreatedAt: time.Unix(1700000000, 0)},
		{ID: "als_dangling", OrgID: "org_1", Name: "dangling", ConfigID: "cfg_missing"},
		{ID: "als_o2", OrgID: "org_2", Name: "other", ConfigID: "cfg_1"},
	}
	s := mustBuild(t, newFakeSource(d), nil)

	var names []string
	for _, a := range s.OrgAliases("org_1") {
		names = append(names, a.Name)
	}
	if want := []string{"alpha", "zeta"}; !slices.Equal(names, want) {
		t.Errorf("OrgAliases(org_1) = %v, want %v", names, want)
	}
	if got := s.OrgAliases("org_1")[0].CreatedAt; !got.Equal(time.Unix(1700000000, 0)) {
		t.Errorf("alias CreatedAt = %v", got)
	}
}

func TestOrgEnumeratorsEmptyOrg(t *testing.T) {
	s := mustBuild(t, newFakeSource(baseData()), nil)
	for _, org := range []string{"org_unknown", ""} {
		if got := s.OrgModels(org); len(got) != 0 {
			t.Errorf("OrgModels(%q) = %v, want empty", org, got)
		}
		if got := s.OrgAliases(org); len(got) != 0 {
			t.Errorf("OrgAliases(%q) = %v, want empty", org, got)
		}
	}
	if got := emptySnapshot().OrgModels("org_1"); len(got) != 0 {
		t.Errorf("empty snapshot lists %v", got)
	}
}

func TestOrgModelsCarryCreatedAt(t *testing.T) {
	d := baseData()
	d.models[0].CreatedAt = time.Unix(1700000001, 0)
	s := mustBuild(t, newFakeSource(d), nil)
	for _, ref := range s.OrgModels("org_1") {
		if ref.Slug == "openai/gpt-5" && !ref.Model.CreatedAt.Equal(time.Unix(1700000001, 0)) {
			t.Errorf("CreatedAt = %v", ref.Model.CreatedAt)
		}
	}
}
