package dataplane

import (
	"cmp"
	"slices"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/telemetry"
)

type counted []string

func (c *counted) CountGuardrail(hits []telemetry.GuardrailHit) {
	for _, h := range hits {
		*c = append(*c, h.GuardrailID+" "+h.Direction+" "+h.Verdict)
	}
	slices.SortFunc(*c, cmp.Compare)
}

// A request counts once per guardrail, direction and verdict, and a job counts
// what it hid or blocked on submission and the rest when it runs.
func TestGuardrailHitCounting(t *testing.T) {
	rep := guardrails.Report{Hits: []guardrails.Hit{
		{Guardrail: "grl_a", Action: guardrails.Block, Count: 3},
		{Guardrail: "grl_a", Action: guardrails.Block, Count: 1},
		{Guardrail: "grl_b", Action: guardrails.Redact, Count: 1},
		{Guardrail: "grl_c", Action: guardrails.Audit, Count: 1},
		{Action: guardrails.Block, Count: 1}, // a policy's own rule
	}}
	const all = "grl_a output blocked,grl_b output redacted,grl_c output audit"
	for name, tt := range map[string]struct {
		job  *jobCall
		want string
	}{
		"request":         {nil, all},
		"job submission":  {&jobCall{reserveOnly: true}, "grl_a output blocked,grl_b output redacted"},
		"job replay":      {&jobCall{reserveOnly: true, replay: true}, ""},
		"job run":         {&jobCall{}, all},
		"job run, replay": {&jobCall{replay: true}, ""},
	} {
		var got counted
		c := &call{h: &chatHandler{guardHits: &got}, job: tt.job}
		c.hits.add("output", rep)
		c.hits.add("output", rep)
		c.countGuard()
		if strings.Join(got, ",") != tt.want {
			t.Errorf("%s = %v, want %s", name, got, tt.want)
		}
	}
	// With no counter, and with nothing matched, nothing happens.
	c := &call{h: &chatHandler{}}
	c.countGuard()
	c.hits.add("input", rep)
	c.countGuard()
}
