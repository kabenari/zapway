package pricing

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/configs"
)

// catalogYAML returns a one-model catalogue. All prices in tests are synthetic.
func catalogYAML(provider, id, in, out string) string {
	return fmt.Sprintf("version: 1\ncurrency: USD\nupdated: 2026-01-01\nmodels:\n  - provider: %s\n    id: %s\n    input_per_mtok: %s\n    output_per_mtok: %s\n", provider, id, in, out)
}

func mustCatalog(t testing.TB, provider, id string, in, out int64) *Catalog {
	t.Helper()
	c := (*Catalog)(nil).WithOverrides([]Entry{{Provider: provider, ID: id, Rates: NewRates(in, out)}})
	return c
}

func mustParse(t *testing.T, y string) *Catalog {
	t.Helper()
	c, err := ParseCatalog([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestParseCatalogOK(t *testing.T) {
	c := mustParse(t, `version: 1
currency: USD
updated: 2026-01-01
models:
  - provider: p
    id: m1
    aliases: [m1-dated]
    input_per_mtok: 2.5
    output_per_mtok: 0.075
    cached_input_per_mtok: 0.0375
    context_window: 128000
    max_output_tokens: 16384
    modalities: [text, image]
`)
	for _, id := range []string{"m1", "m1-dated"} {
		r, ok := c.Lookup("p", id)
		if !ok || r.Input != 2_500_000_000 || r.Output != 75_000_000 || r.CachedInput != 37_500_000 || !r.Priced() {
			t.Fatalf("Lookup(%s) = %+v, %v", id, r, ok)
		}
	}
	if e := c.entries[priceKey{"p", "m1"}]; e.Meta.ContextWindow != 128000 || e.Meta.MaxOutputTokens != 16384 || len(e.Meta.Modalities) != 2 {
		t.Fatalf("meta = %+v", e.Meta)
	}
	if _, ok := c.Lookup("other", "m1"); ok {
		t.Fatal("lookup must be keyed by provider type")
	}
	if _, ok := c.Lookup("p", "M1"); ok {
		t.Fatal("lookup must be case-sensitive")
	}
	if info := c.Info(); info.Version != 1 || info.Models != 1 || info.Updated != "2026-01-01" {
		t.Fatalf("Info = %+v", info)
	}
}

func TestCatalogMeta(t *testing.T) {
	c := mustParse(t, `version: 1
currency: USD
updated: 2026-01-01
models:
  - provider: p
    id: m1
    aliases: [m1-dated]
    input_per_mtok: 1
    output_per_mtok: 2
    context_window: 128000
    max_output_tokens: 16384
`)
	for _, id := range []string{"m1", "m1-dated"} {
		m, ok := c.Meta("p", id)
		if !ok || m.MaxOutputTokens != 16384 || m.ContextWindow != 128000 {
			t.Errorf("Meta(p, %s) = %+v, %v", id, m, ok)
		}
	}
	if m, ok := c.Meta("p", "unknown"); ok || m.MaxOutputTokens != 0 {
		t.Errorf("unknown model = %+v, %v; want zero, false", m, ok)
	}
	if _, ok := c.Meta("other", "m1"); ok {
		t.Error("Meta must be keyed by provider type")
	}
	var nilCat *Catalog
	if _, ok := nilCat.Meta("p", "m1"); ok {
		t.Error("a nil catalogue must report false")
	}
	if n := testing.AllocsPerRun(100, func() { _, _ = c.Meta("p", "m1-dated") }); n != 0 {
		t.Errorf("Meta allocates %v times per call", n)
	}
}

func TestParseCatalogRejects(t *testing.T) {
	const head = "version: 1\ncurrency: USD\nupdated: 2026-01-01\n"
	row := func(extra string) string {
		return head + "models:\n  - provider: p\n    id: m\n" + extra
	}
	tests := map[string]string{
		"unknown field":      row("    input_per_mtok: 1\n    output_per_mtok: 1\n    bogus: 7777\n"),
		"missing input":      row("    output_per_mtok: 1\n"),
		"missing output":     row("    input_per_mtok: 1\n"),
		"negative":           row("    input_per_mtok: -4242\n    output_per_mtok: 1\n"),
		"nan":                row("    input_per_mtok: .nan\n    output_per_mtok: 1\n"),
		"inf":                row("    input_per_mtok: 1\n    output_per_mtok: .inf\n"),
		"too large":          row("    input_per_mtok: 1000001\n    output_per_mtok: 1\n"),
		"cached above input": row("    input_per_mtok: 1\n    output_per_mtok: 1\n    cached_input_per_mtok: 3131\n"),
		"duplicate":          row("    input_per_mtok: 1\n    output_per_mtok: 1\n") + "  - provider: p\n    id: m\n    input_per_mtok: 1\n    output_per_mtok: 1\n",
		"alias vs id":        row("    input_per_mtok: 1\n    output_per_mtok: 1\n") + "  - provider: p\n    id: n\n    aliases: [m]\n    input_per_mtok: 1\n    output_per_mtok: 1\n",
		"currency":           "version: 1\ncurrency: EUR\nupdated: 2026-01-01\nmodels: []\n",
		"version":            "version: 2\ncurrency: USD\nupdated: 2026-01-01\nmodels: []\n",
		"second document":    head + "models: []\n---\nversion: 1\n",
		"empty":              "",
		"bad date":           "version: 1\ncurrency: USD\nupdated: yesterday\nmodels: []\n",
		"string price":       row("    input_per_mtok: secret-token\n    output_per_mtok: 1\n"),
	}
	for name, y := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCatalog([]byte(y))
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
			for _, leak := range []string{"7777", "4242", "3131", "secret-token", "1000001"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error leaks %q: %v", leak, err)
				}
			}
		})
	}
}

func TestShippedCatalogueIsValid(t *testing.T) {
	c, err := ParseCatalog(configs.PricingYAML())
	if err != nil {
		t.Fatal(err)
	}
	info := c.Info()
	d, err := time.Parse(dateLayout, info.Updated)
	if err != nil {
		t.Fatalf("updated %q: %v", info.Updated, err)
	}
	if d.After(time.Now().UTC().Add(24 * time.Hour)) {
		t.Fatalf("updated %s is in the future", info.Updated)
	}
	// Row content is data, checked by review; any row that is present must be
	// priced and have a known provider type shape.
	for k, e := range c.entries {
		if k.provider == "" || !e.Rates.Priced() {
			t.Errorf("bad row %+v", k)
		}
	}
}

func TestParseOverridesPartialEntry(t *testing.T) {
	es, err := ParseOverrides([]byte("version: 1\ncurrency: USD\nmodels:\n  - provider: p\n    id: m\n    output_per_mtok: 9\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 1 || es[0].Rates.Output != 9_000_000_000 || es[0].Rates.Priced() {
		t.Fatalf("entries = %+v", es)
	}
}

func TestWithOverridesPerFieldMerge(t *testing.T) {
	c := mustParse(t, `version: 1
currency: USD
updated: 2026-01-01
models:
  - provider: p
    id: m
    input_per_mtok: 1
    output_per_mtok: 2
    cached_input_per_mtok: 0.5
`)
	es, err := ParseOverrides([]byte("version: 1\ncurrency: USD\nmodels:\n  - provider: p\n    id: m\n    output_per_mtok: 9\n"))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := c.WithOverrides(es).Lookup("p", "m")
	if r.Input != 1e9 || r.Output != 9e9 || r.CachedInput != 5e8 {
		t.Fatalf("rates = %+v", r)
	}
	if orig, _ := c.Lookup("p", "m"); orig.Output != 2e9 {
		t.Fatal("WithOverrides mutated the receiver")
	}
}

func TestOverrideDefinesNewModel(t *testing.T) {
	es, err := ParseOverrides([]byte("version: 1\ncurrency: USD\nmodels:\n  - provider: p\n    id: new\n    input_per_mtok: 1\n    output_per_mtok: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	c := (*Catalog)(nil).WithOverrides(es)
	if r, ok := c.Resolve("p", "new", Rates{}); !ok || r.Input != 1e9 {
		t.Fatalf("Resolve = %+v, %v", r, ok)
	}
	if got := c.Info().OverrideModels; got != 1 {
		t.Fatalf("OverrideModels = %d", got)
	}
}

func TestOverridePartialForUnknownModelWarns(t *testing.T) {
	es, err := ParseOverrides([]byte("version: 1\ncurrency: USD\nmodels:\n  - provider: p\n    id: gone\n    output_per_mtok: 9\n"))
	if err != nil {
		t.Fatal(err)
	}
	c := mustParse(t, catalogYAML("p", "m", "1", "2")).WithOverrides(es)
	if _, priced := c.Resolve("p", "gone", Rates{}); priced {
		t.Fatal("partial override for an unknown model must stay unpriced")
	}
	if w := c.Warnings(); len(w) != 1 || !strings.Contains(w[0], "p/gone") {
		t.Fatalf("warnings = %v", w)
	}
}

func TestUpgradeRemovingModelDoesNotBreakLoad(t *testing.T) {
	TestOverridePartialForUnknownModelWarns(t)
}

func TestResolveLayerOrder(t *testing.T) {
	cat := mustParse(t, `version: 1
currency: USD
updated: 2026-01-01
models:
  - provider: p
    id: m
    input_per_mtok: 1
    output_per_mtok: 1
    cached_input_per_mtok: 1
`)
	file, err := ParseOverrides([]byte("version: 1\ncurrency: USD\nmodels:\n  - provider: p\n    id: m\n    input_per_mtok: 2\n    output_per_mtok: 2\n    cached_input_per_mtok: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	withFile := cat.WithOverrides(file)
	model, err := ParseModelOverride([]byte(`{"input_per_mtok":3,"output_per_mtok":3,"cached_input_per_mtok":3}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		c    *Catalog
		m    Rates
		want int64
	}{
		"catalogue":  {cat, Rates{}, 1e9},
		"file":       {withFile, Rates{}, 2e9},
		"model":      {withFile, model, 3e9},
		"model only": {nil, model, 3e9},
	} {
		r, priced := tc.c.Resolve("p", "m", tc.m)
		if !priced || r.Input != tc.want || r.Output != tc.want || r.CachedInput != tc.want {
			t.Errorf("%s: %+v priced=%v, want all %d", name, r, priced, tc.want)
		}
	}
	if _, priced := cat.Resolve("p", "unknown", Rates{}); priced {
		t.Error("unknown model must be unpriced")
	}
}

func TestResolveNilCatalog(t *testing.T) {
	var c *Catalog
	if _, ok := c.Resolve("p", "m", NewRates(1, 2)); !ok {
		t.Error("nil catalogue with a full override must be priced")
	}
	if _, ok := c.Resolve("p", "m", Rates{}); ok {
		t.Error("nil catalogue with no override must be unpriced")
	}
	if c.Warnings() != nil || c.Info() != (Info{}) {
		t.Error("nil catalogue must be empty")
	}
}

func TestOverridesSurviveCatalogueUpgrade(t *testing.T) {
	v1 := mustParse(t, `version: 1
currency: USD
updated: 2026-01-01
models:
  - {provider: p, id: A, input_per_mtok: 1.0, output_per_mtok: 2.0}
  - {provider: p, id: B, input_per_mtok: 3.0, output_per_mtok: 4.0}
`)
	v2 := mustParse(t, `version: 1
currency: USD
updated: 2026-02-01
models:
  - {provider: p, id: A, input_per_mtok: 1.5, output_per_mtok: 2.5}
  - {provider: p, id: B, input_per_mtok: 3.5, output_per_mtok: 4.5}
  - {provider: p, id: C, input_per_mtok: 5.0, output_per_mtok: 6.0}
`)
	over := []byte(`version: 1
currency: USD
models:
  - {provider: p, id: A, output_per_mtok: 9.0}
  - {provider: p, id: D, input_per_mtok: 7.0, output_per_mtok: 8.0}
`)
	apply := func(c *Catalog) *Catalog {
		es, err := ParseOverrides(over)
		if err != nil {
			t.Fatal(err)
		}
		return c.WithOverrides(es)
	}
	before, after := apply(v1), apply(v2)
	want := func(c *Catalog, id string, in, out int64) {
		t.Helper()
		r, priced := c.Resolve("p", id, Rates{})
		if !priced || r.Input != in || r.Output != out {
			t.Errorf("%s = %+v priced=%v, want %d/%d", id, r, priced, in, out)
		}
	}
	want(before, "A", 1e9, 9e9)
	want(after, "A", 1.5e9, 9e9) // catalogue input arrives, operator output stays
	want(before, "B", 3e9, 4e9)
	want(after, "B", 3.5e9, 4.5e9)
	want(after, "C", 5e9, 6e9)
	want(before, "D", 7e9, 8e9)
	want(after, "D", 7e9, 8e9) // dropped from the catalogue, stands alone
	if len(after.Warnings()) != 0 {
		t.Fatalf("warnings = %v", after.Warnings())
	}
}
