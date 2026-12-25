package pricing

import (
	"math"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
)

func usage(prompt, completion, cached int) canonical.Usage {
	return canonical.Usage{PromptTokens: prompt, CompletionTokens: completion, CachedTokens: cached}
}

func TestCostExact(t *testing.T) {
	tests := []struct {
		name string
		r    Rates
		u    canonical.Usage
		want int64
	}{
		{"no cache", NewRates(1_000_000_000, 2_000_000_000), usage(3, 1, 0), 5000},
		{"cached defaults to input", NewRates(1_000_000_000, 2_000_000_000), usage(10, 0, 4), 10_000},
		{"cached own rate", NewRates(1_000_000_000, 2_000_000_000).WithCachedInput(500_000_000), usage(10, 0, 4), 8_000},
		{"cached above prompt clamped", NewRates(1_000_000_000, 0).WithCachedInput(500_000_000), usage(4, 0, 10), 2_000},
		{"negative tokens clamped", NewRates(1_000_000_000, 2_000_000_000), usage(-5, -7, -1), 0},
		{"all zero", NewRates(1_000_000_000, 2_000_000_000), usage(0, 0, 0), 0},
		{"free model", NewRates(0, 0), usage(1000, 1000, 0), 0},
		{"round half up", NewRates(500_000, 0), usage(1, 0, 0), 1},
		{"round down", NewRates(499_999, 0), usage(1, 0, 0), 0},
		// 1 in at 400_000 plus 1 out at 400_000 is 0.8, which rounds once to 1.
		// Rounding each component would give 0 + 0.
		{"rounds once", NewRates(400_000, 400_000), usage(1, 1, 0), 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.r.Priced() {
				t.Fatal("rates should be priced")
			}
			if got := tc.r.Cost(tc.u); got != tc.want {
				t.Fatalf("Cost = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestCostSaturates(t *testing.T) {
	// The plan said 1e15, but 2 × 4e9 × 1e15 / 1e6 = 8e18 is below MaxInt64.
	r := NewRates(1e16, 1e16)
	if got := r.Cost(usage(4_000_000_000, 4_000_000_000, 0)); got != math.MaxInt64 {
		t.Fatalf("Cost = %d, want MaxInt64", got)
	}
	huge := NewRates(math.MaxInt64, math.MaxInt64)
	if got := huge.Cost(usage(math.MaxInt32, math.MaxInt32, 0)); got != math.MaxInt64 {
		t.Fatalf("Cost = %d, want MaxInt64", got)
	}
}

func TestPricedRequiresInputAndOutput(t *testing.T) {
	onlyIn, err := ParseModelOverride([]byte(`{"input_per_mtok": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	onlyOut, err := ParseModelOverride([]byte(`{"output_per_mtok": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]Rates{"input only": onlyIn, "output only": onlyOut, "zero": {}} {
		if r.Priced() {
			t.Errorf("%s: Priced() = true", name)
		}
		if got := r.Cost(usage(1000, 1000, 0)); got != 0 {
			t.Errorf("%s: Cost = %d, want 0", name, got)
		}
	}
}

func TestMergePerField(t *testing.T) {
	base := NewRates(1, 2).WithCachedInput(3)
	over, err := ParseModelOverride([]byte(`{"output_per_mtok": 0.000000009}`))
	if err != nil {
		t.Fatal(err)
	}
	got := Merge(base, over)
	if got.Input != 1 || got.Output != 9 || got.CachedInput != 3 {
		t.Fatalf("Merge = %+v", got)
	}
	if got := Merge(Rates{}, NewRates(5, 6)); got.Input != 5 || got.Output != 6 || !got.Priced() {
		t.Fatalf("Merge into empty = %+v", got)
	}
	if got := Merge(base, Rates{}); got != base {
		t.Fatalf("Merge with empty override changed base: %+v", got)
	}
}

func TestFormatUSD(t *testing.T) {
	for in, want := range map[int64]string{
		0:             "0.000000000",
		123450:        "0.000123450",
		1_500_000_000: "1.500000000",
		-5:            "0.000000000",
	} {
		if got := FormatUSD(in); got != want {
			t.Errorf("FormatUSD(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveAndCostDoNotAllocate(t *testing.T) {
	c := mustCatalog(t, "openai", "gpt-x", 1, 2)
	over := NewRates(5, 6)
	u := usage(100, 50, 10)
	var sink int64
	allocs := testing.AllocsPerRun(100, func() {
		r, _ := c.Resolve("openai", "gpt-x", over)
		sink += r.Cost(u)
	})
	if allocs != 0 {
		t.Fatalf("allocs = %v, want 0", allocs)
	}
	_ = sink
}

func BenchmarkResolveAndCost(b *testing.B) {
	c, err := ParseCatalog([]byte(catalogYAML("openai", "gpt-x", "1.0", "2.0")))
	if err != nil {
		b.Fatal(err)
	}
	u := usage(100, 50, 10)
	b.ReportAllocs()
	var sink int64
	for b.Loop() {
		r, _ := c.Resolve("openai", "gpt-x", Rates{})
		sink += r.Cost(u)
	}
	_ = sink
}
