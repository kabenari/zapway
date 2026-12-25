package pricing

import (
	"errors"
	"strings"
	"testing"
)

func TestParseModelOverride(t *testing.T) {
	ok := map[string]struct{ in, out, cached int64 }{
		`{}`:                      {},
		`{"input_per_mtok": 1.5}`: {in: 1_500_000_000},
		`{"input_per_mtok":2,"output_per_mtok":3,"cached_input_per_mtok":1}`: {2e9, 3e9, 1e9},
	}
	for raw, want := range ok {
		r, err := ParseModelOverride([]byte(raw))
		if err != nil {
			t.Errorf("%s: %v", raw, err)
			continue
		}
		if r.Input != want.in || r.Output != want.out || r.CachedInput != want.cached {
			t.Errorf("%s: %+v", raw, r)
		}
	}
	if r, _ := ParseModelOverride([]byte(`{}`)); r != (Rates{}) {
		t.Error("{} must give the zero Rates")
	}

	bad := map[string]string{
		"unknown key": `{"bogus_key_9191": 1}`,
		"string":      `{"input_per_mtok": "7373"}`,
		"negative":    `{"input_per_mtok": -5151}`,
		"too large":   `{"output_per_mtok": 2000000}`,
		"null":        `null`,
		"array":       `[1,2]`,
		"null value":  `{"input_per_mtok": null}`,
		"cached high": `{"input_per_mtok": 1, "cached_input_per_mtok": 2}`,
	}
	for name, raw := range bad {
		t.Run(name, func(t *testing.T) {
			_, err := ParseModelOverride([]byte(raw))
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v", err)
			}
			for _, leak := range []string{"9191", "7373", "5151", "2000000"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error leaks %q: %v", leak, err)
				}
			}
		})
	}
	if _, err := ParseModelOverride([]byte(`{"input_per_mtok": "x"}`)); err == nil || !strings.Contains(err.Error(), "input_per_mtok") {
		t.Fatalf("error should name the key: %v", err)
	}
}
