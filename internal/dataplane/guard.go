package dataplane

// Guardrails (WI-37). Requests are checked as the raw body, before anything is
// decoded from it, routed, cached or logged. Replies are checked on the way to
// the client, cached ones included. Only rule ids and counts are logged.

import (
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/policy"
)

// TagGuardrail is the usage-event tag of a request a guardrail acted on; its
// value is one of the verdicts below.
const TagGuardrail = "gw.guardrail"

// Verdicts, weakest first.
var verdicts = []string{"", "skipped", "audit", "redacted", "terminated", "blocked"}

var (
	errContentBlocked = apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "content_blocked",
		Message: "The request was blocked by a guardrail."}
	errGuardInput = apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "guardrail_unreadable",
		Message: "A guardrail could not read this request, so it was not sent."}
	errGuardOutput = apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "guardrail_failed",
		Message: "A guardrail could not read the reply, so it was withheld."}
)

// guardInput checks a request body and returns the one to use from here on. It
// keeps the checked body for the request log. It writes the error itself when
// ok is false.
func (c *call) guardInput(eff *policy.Effective, raw []byte) (body []byte, ok bool) {
	c.setGuards(eff)
	body, rep, err := c.guard.Input(c.ev.Surface, raw)
	switch {
	case errors.Is(err, guardrails.ErrNotJSON):
		c.reject(errInvalidRequest("The request body is not a JSON object."))
		return nil, false
	case err != nil:
		c.note("input", "blocked")
		c.reject(errGuardInput)
		return nil, false
	}
	c.noteReport("input", rep, "blocked")
	if rep.Has(guardrails.Block) {
		c.reject(errContentBlocked)
		return nil, false
	}
	if len(c.inputChecks()) > 0 {
		if body, ok = c.checkInput(body); !ok {
			return nil, false
		}
	}
	c.keepRequest(body)
	if c.job != nil && c.job.reserveOnly {
		c.job.body = body
	}
	return body, true
}

// guardOutput checks a complete reply and returns what may be sent. It writes
// the error itself when ok is false.
func (c *call) guardOutput(reply []byte) ([]byte, bool) {
	out, rep, err := c.guard.Output(c.ev.Surface, reply)
	if err != nil {
		c.note("output", "blocked")
		c.reject(errGuardOutput)
		return nil, false
	}
	c.noteReport("output", rep, "blocked")
	if len(c.outputChecks()) > 0 && !rep.Has(guardrails.Block) {
		return c.checkOutput(out)
	}
	return out, true
}

// noteStream records the verdict of a streamed reply; s may be nil.
func (c *call) noteStream(s *guardrails.Stream) {
	if s != nil {
		// After a disconnect text is still held: check it, so that the audit
		// verdict stands and the request log is withheld. The output is dropped.
		s.Close()
		rep := s.Report()
		c.noteReport("output", rep, "terminated")
		// No check saw content that could not be read.
		if specs := c.outputChecks(); len(specs) > 0 && (rep.Skipped || rep.Failed) {
			c.applyChecks("output", c.h.checker.Run(c.r.Context(), specs, guardcheck.DirReply, nil, true), "terminated")
		}
	}
}

// noteReport logs each rule that matched and records the strongest verdict.
// stopped is what a block means here.
func (c *call) noteReport(direction string, rep guardrails.Report, stopped string) {
	if rep.Skipped {
		c.note(direction, "skipped")
	}
	if rep.Failed {
		c.note(direction, stopped)
	}
	c.hits.add(direction, rep)
	for _, h := range rep.Hits {
		verdict := stopped
		switch h.Action {
		case guardrails.Audit:
			verdict = "audit"
			// The content that matched was left in place: keep it out of the
			// request log.
			c.capture = false
		case guardrails.Redact:
			verdict = "redacted"
		case guardrails.Block:
			c.capture = false
		}
		c.h.log.Info("guardrail", "trace_id", c.ev.TraceID, "direction", direction,
			"rule", h.Rule, "action", string(h.Action), "matches", h.Count)
		c.raise(verdict)
	}
}

// note logs a verdict that no single rule made.
func (c *call) note(direction, verdict string) {
	if verdict != "skipped" {
		c.capture = false
	}
	c.h.log.Warn("guardrail could not read the content", "trace_id", c.ev.TraceID, "direction", direction, "verdict", verdict)
	c.raise(verdict)
}

func (c *call) raise(verdict string) {
	if slices.Index(verdicts, verdict) > slices.Index(verdicts, c.verdict) {
		c.verdict = verdict
	}
}

// tagVerdict puts the verdict on the usage event. The request's tag map is not
// mutated.
func (c *call) tagVerdict() {
	if c.verdict == "" {
		return
	}
	tags := make(map[string]string, len(c.ev.Tags)+1)
	maps.Copy(tags, c.ev.Tags)
	tags[TagGuardrail] = c.verdict
	c.ev.Tags = tags
}
