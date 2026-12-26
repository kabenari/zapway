package policy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

func TestParseRateLimits(t *testing.T) {
	for _, raw := range []string{`{}`, `{"rate_limits":null}`} {
		b, err := Parse(json.RawMessage(raw))
		if err != nil || b.RateLimits != nil {
			t.Errorf("Parse(%s) = %+v, %v; want nil RateLimits", raw, b.RateLimits, err)
		}
	}
	b, err := Parse(json.RawMessage(`{"rate_limits":{"rpm":0,"tpm":5}}`))
	if err != nil {
		t.Fatal(err)
	}
	if b.RateLimits == nil || b.RateLimits.RPM == nil || *b.RateLimits.RPM != 0 || *b.RateLimits.TPM != 5 {
		t.Fatalf("RateLimits = %+v", b.RateLimits)
	}
	b, err = Parse(json.RawMessage(`{"rate_limits":{"tpm":7}}`))
	if err != nil || b.RateLimits.RPM != nil || *b.RateLimits.TPM != 7 {
		t.Fatalf("partial rate limits = %+v, %v", b.RateLimits, err)
	}

	bad := map[string]string{
		"negative":   `{"rate_limits":{"rpm":-1}}`,
		"string":     `{"rate_limits":{"rpm":"SECRET-body-text"}}`,
		"quoted num": `{"rate_limits":{"rpm":"12"}}`,
		"float":      `{"rate_limits":{"tpm":1.5}}`,
		"too big":    `{"rate_limits":{"tpm":1000000001}}`,
		"array":      `{"rate_limits":[1]}`,
		"scalar":     `{"rate_limits":5}`,
		"bool":       `{"rate_limits":{"rpm":true}}`,
	}
	for name, raw := range bad {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(json.RawMessage(raw))
			if !errors.Is(err, ErrInvalidBody) {
				t.Fatalf("err = %v, want ErrInvalidBody", err)
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("error echoes body text: %v", err)
			}
		})
	}
	if _, err := Parse(json.RawMessage(`{"rate_limits":{"rpm":1000000000}}`)); err != nil {
		t.Errorf("MaxRateLimit rejected: %v", err)
	}
}

func TestParseBudgetEnforcement(t *testing.T) {
	for _, v := range []string{"soft", "strict"} {
		b, err := Parse(json.RawMessage(`{"budget_enforcement":"` + v + `"}`))
		if err != nil || b.BudgetEnforcement != v {
			t.Errorf("%s: %+v, %v", v, b, err)
		}
	}
	for _, raw := range []string{`{"budget_enforcement":""}`, `{"budget_enforcement":"hard"}`, `{"budget_enforcement":1}`} {
		if _, err := Parse(json.RawMessage(raw)); !errors.Is(err, ErrInvalidBody) {
			t.Errorf("Parse(%s) err = %v, want ErrInvalidBody", raw, err)
		}
	}
}

func TestParseDefaultOutputReservation(t *testing.T) {
	for _, n := range []string{"1", "1000000"} {
		b, err := Parse(json.RawMessage(`{"default_output_reservation":` + n + `}`))
		if err != nil || b.DefaultOutputReservation == nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	for _, n := range []string{"0", "-5", "1000001", "1.5", `"7"`, "true"} {
		if _, err := Parse(json.RawMessage(`{"default_output_reservation":` + n + `}`)); !errors.Is(err, ErrInvalidBody) {
			t.Errorf("%s: err = %v, want ErrInvalidBody", n, err)
		}
	}
}

func i64(n int64) *int64 { return &n }
func ip(n int) *int      { return &n }

func TestMergeRateLimitsStrictestPerField(t *testing.T) {
	org := sb(store.ScopeOrg, Body{RateLimits: &RateLimits{RPM: i64(100), TPM: i64(1000)}})
	tests := []struct {
		name     string
		key      RateLimits
		rpm, tpm int64
	}{
		{"lower tpm", RateLimits{TPM: i64(50)}, 100, 50},
		{"lower rpm", RateLimits{RPM: i64(7)}, 7, 1000},
		{"higher values lift nothing", RateLimits{RPM: i64(500), TPM: i64(5000)}, 100, 1000},
		{"zero lifts nothing", RateLimits{RPM: i64(0), TPM: i64(0)}, 100, 1000},
	}
	for _, tc := range tests {
		e := Merge(org, sb(store.ScopeKey, Body{RateLimits: &tc.key}))
		if e.RPM() != tc.rpm || e.TPM() != tc.tpm {
			t.Errorf("%s: rpm,tpm = %d,%d; want %d,%d", tc.name, e.RPM(), e.TPM(), tc.rpm, tc.tpm)
		}
	}
}

func TestMergeEnforcementAndReservation(t *testing.T) {
	open := Merge()
	if open.Enforcement() != EnforceSoft || open.DefaultOutputReservation() != 4096 {
		t.Errorf("defaults = %s, %d", open.Enforcement(), open.DefaultOutputReservation())
	}
	org := sb(store.ScopeOrg, Body{BudgetEnforcement: "strict", DefaultOutputReservation: ip(2048)})
	team := sb(store.ScopeTeam, Body{BudgetEnforcement: "soft"})
	key := sb(store.ScopeKey, Body{DefaultOutputReservation: ip(512)})
	e := Merge(org, team, key)
	if e.Enforcement() != EnforceStrict {
		t.Errorf("Enforcement = %s, want strict (any level wins)", e.Enforcement())
	}
	if e.DefaultOutputReservation() != 2048 {
		t.Errorf("DefaultOutputReservation = %d, want the largest, 2048", e.DefaultOutputReservation())
	}
	if got := Merge(org).Enforcement(); got != EnforceStrict {
		t.Errorf("org-only Enforcement = %s", got)
	}
}
