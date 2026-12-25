package snapshot

import (
	"strings"
	"testing"
)

func TestBuildParsesModelPricing(t *testing.T) {
	d := baseData()
	for i := range d.models {
		switch d.models[i].ID {
		case "mdl_gpt5":
			d.models[i].PricingOverride = []byte(`{"input_per_mtok": 1, "output_per_mtok": 2}`)
		case "mdl_llama":
			d.models[i].PricingOverride = []byte(`{}`)
		case "mdl_other":
			d.models[i].PricingOverride = []byte(`{"input_per_mtok": "leak-4747"}`)
		}
	}
	s := mustBuild(t, newFakeSource(d), nil)

	m, _, ok := s.Model("org_1", "openai/gpt-5")
	if !ok || !m.Pricing.Priced() || m.Pricing.Input != 1e9 || m.Pricing.Output != 2e9 {
		t.Fatalf("valid override: ok=%v pricing=%+v", ok, m)
	}
	m, _, ok = s.Model("org_1", "huggingface/meta-llama/Llama-3.1-8B")
	if !ok || m.Pricing.Priced() || m.Pricing.Input != 0 || m.Pricing.Output != 0 {
		t.Fatalf("empty override: ok=%v pricing=%+v", ok, m)
	}
	m, _, ok = s.Model("org_2", "openai/gpt-5")
	if !ok || m.Pricing.Priced() {
		t.Fatalf("invalid override must keep the model resolvable and unpriced: ok=%v %+v", ok, m)
	}

	var got []Issue
	for _, is := range s.Issues() {
		if is.Kind == IssueInvalidPricingOverride {
			got = append(got, is)
		}
	}
	if len(got) != 1 || got[0].Resource != "model" || got[0].ID != "mdl_other" {
		t.Fatalf("issues = %+v, want exactly one for mdl_other", s.Issues())
	}
	if strings.Contains(got[0].Detail, "leak-4747") || strings.Contains(got[0].Detail, "input_per_mtok") {
		t.Fatalf("issue detail leaks stored text: %q", got[0].Detail)
	}
	for _, is := range s.Issues() {
		if is.Kind == IssueInvalidPricingOverride && is.ID != "mdl_other" {
			t.Errorf("unexpected issue %+v", is)
		}
	}
}
