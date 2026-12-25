package policy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

// Org, team and key in that order: tracing is most specific wins, zero_retention
// at any level wins over everything.
func TestMergeTracingAndZeroRetention(t *testing.T) {
	const on, off, zr, noZR = `{"tracing":true}`, `{"tracing":false}`, `{"zero_retention":true}`, `{"zero_retention":false}`
	for _, tc := range []struct {
		org, team, key string
		tracing, zero  bool
	}{
		{"", "", "", false, false},
		{on, "", "", true, false},
		{"", on, "", true, false},
		{"", "", on, true, false},
		{on, off, "", false, false},
		{on, "", off, false, false},
		{off, "", on, true, false},
		{on, `{"tracing":null}`, "", true, false},
		{zr, on, on, false, true},
		{on, zr, on, false, true},
		{on, on, zr, false, true},
		{`{"tracing":true,"zero_retention":true}`, "", noZR, false, true},
		{noZR, "", on, true, false},
	} {
		var bodies []ScopedBody
		for i, raw := range []string{tc.org, tc.team, tc.key} {
			b, err := Parse(json.RawMessage(raw))
			if err != nil {
				t.Fatal(err)
			}
			bodies = append(bodies, ScopedBody{Scope: []store.ScopeType{store.ScopeOrg, store.ScopeTeam, store.ScopeKey}[i], Body: b})
		}
		e := Merge(bodies...)
		if e.Tracing() != tc.tracing || e.ZeroRetention() != tc.zero {
			t.Errorf("org %s team %s key %s: tracing %v zero %v, want %v %v", tc.org, tc.team, tc.key, e.Tracing(), e.ZeroRetention(), tc.tracing, tc.zero)
		}
	}
}

func TestParseRejectsNonBooleanFlags(t *testing.T) {
	for _, raw := range []string{`{"tracing":"yes"}`, `{"zero_retention":1}`} {
		_, err := Parse(json.RawMessage(raw))
		if !errors.Is(err, ErrInvalidBody) || strings.Contains(err.Error(), "yes") {
			t.Errorf("Parse(%s) = %v, want ErrInvalidBody", raw, err)
		}
	}
}
