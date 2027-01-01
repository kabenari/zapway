package dataplane

// Counting the requests each named guardrail acted on (WI-78). One request
// counts once per guardrail, direction and verdict, however often it is checked.

import (
	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/telemetry"
)

// GuardrailCounter counts guardrail hits. It must not block or do I/O.
// *telemetry.Pipeline satisfies it.
type GuardrailCounter interface {
	CountGuardrail(hits []telemetry.GuardrailHit)
}

// hitSet is what one request matched; nil until something does.
type hitSet map[telemetry.GuardrailHit]struct{}

var hitVerdicts = map[guardrails.Action]string{guardrails.Block: "blocked", guardrails.Redact: "redacted", guardrails.Audit: "audit"}

// add notes the hits of named guardrails; rules written in a policy are not
// counted.
func (s *hitSet) add(direction string, rep guardrails.Report) {
	for _, h := range rep.Hits {
		if h.Guardrail == "" {
			continue
		}
		if *s == nil {
			*s = hitSet{}
		}
		(*s)[telemetry.GuardrailHit{GuardrailID: h.Guardrail, Direction: direction, Verdict: hitVerdicts[h.Action]}] = struct{}{}
	}
}

// addCheck notes what an outside check did.
func (s *hitSet) addCheck(direction, id, verdict string) {
	if *s == nil {
		*s = hitSet{}
	}
	(*s)[telemetry.GuardrailHit{GuardrailID: id, Direction: direction, Verdict: verdict}] = struct{}{}
}

// count hands the set to to, leaving out the verdicts skip names.
func (s hitSet) count(to GuardrailCounter, skip string) {
	if len(s) == 0 || to == nil {
		return
	}
	hits := make([]telemetry.GuardrailHit, 0, len(s))
	for h := range s {
		if h.Verdict != skip {
			hits = append(hits, h)
		}
	}
	to.CountGuardrail(hits)
}

// countGuard counts what a finished request matched. A job's submission counts
// what it blocked and hid; its run checks the same text again and counts the
// rest. A replayed reservation was counted when it was first made.
func (c *call) countGuard() {
	switch {
	case c.job != nil && c.job.replay:
	case c.job != nil && c.job.reserveOnly:
		c.hits.count(c.h.guardHits, hitVerdicts[guardrails.Audit])
	default:
		c.hits.count(c.h.guardHits, "")
	}
}
