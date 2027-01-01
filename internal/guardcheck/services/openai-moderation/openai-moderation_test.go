package openaimoderation_test

import (
	"testing"

	"github.com/zapway/zapway/internal/guardcheck"
	_ "github.com/zapway/zapway/internal/guardcheck/services/openai-moderation"
	"github.com/zapway/zapway/internal/guardcheck/servicetest"
)

const id = "openai-moderation"

func TestService(t *testing.T) { servicetest.Run(t, id) }

// TestResults: any result counts, whatever their number; chosen categories
// narrow it, and one the reply does not rate is a failure.
func TestResults(t *testing.T) {
	const two = `{"results":[{"flagged":false,"categories":{"violence":false,"hate":false}},` +
		`{"flagged":true,"categories":{"violence":true,"hate":false}}]}`
	s := servicetest.Load(t)
	for name, tc := range map[string]struct {
		categories, body string
		want             guardcheck.Action
	}{
		"any flagged":        {"", two, guardcheck.Block},
		"chosen hit":         {"hate, violence", two, guardcheck.Block},
		"chosen miss":        {"hate", two, guardcheck.Allow},
		"not in the reply":   {"violense", two, ""},
		"no results":         {"", `{"results":[]}`, ""},
		"a result unflagged": {"", `{"results":[{"flagged":false},{}]}`, ""},
	} {
		svc := servicetest.NewService(t, func(servicetest.Request) (int, string) { return 200, tc.body })
		c := svc.Checker(t, id, map[string]string{"categories": tc.categories}, s.Secrets)
		v, err := c.Check(t.Context(), guardcheck.Request{Texts: []string{"a", "b", "c"}})
		if v.Action != tc.want || (tc.want == "") != (err != nil) {
			t.Errorf("%s: %q, %v, want %q", name, v.Action, err, tc.want)
		}
	}
}
