package dataplane

// The outside checks of guardrails (WI-79): an admin's web service or an AI
// judge. They run after the fixed rules, on what those left, through
// internal/guardcheck. Only guardrail ids, verdicts and fixed phrases are logged.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/telemetry"
)

// SourceGuardrail is the TagSource value of an AI judge's calls. No guardrail
// applies to them, and they are never cached or request logged.
const SourceGuardrail = "guardrail"

var (
	errCheckInput = apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "guardrail_failed",
		Message: "A guardrail check could not be completed, so the request was not sent."}
	errCheckOutput = apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "guardrail_failed",
		Message: "A guardrail check could not be completed, so the reply was withheld."}
)

// Checks returns the runner of the outside checks, shared with the admin plane.
func (g *Gateway) Checks() *guardcheck.Runner { return g.chat.checker }

// setGuards takes the rules and checks of eff for this call. A judge's call has
// neither, or a guardrail on the judge's key would ask the judge again. A job is
// checked by outside checks when it runs, so that it pays for them once.
func (c *call) setGuards(eff *policy.Effective) {
	c.guard, c.checks = eff.Guardrails(), eff.RunChecks()
	switch {
	case c.job == nil:
	case c.job.judge:
		c.guard, c.checks = nil, nil
	case c.job.reserveOnly || c.job.replay:
		c.checks = nil
	}
}

func (c *call) inputChecks() []guardcheck.Spec {
	if c.checks == nil {
		return nil
	}
	return c.checks.Input
}

func (c *call) outputChecks() []guardcheck.Spec {
	if c.checks == nil {
		return nil
	}
	return c.checks.Output
}

// acts reports whether some check may change or stop something.
func acts(specs []guardcheck.Spec) bool {
	return slices.ContainsFunc(specs, func(s guardcheck.Spec) bool { return s.Check.Mode == guardcheck.ModeAct })
}

// applyChecks records what the checks did. It reports false when the text must
// not go on; stopped is what that means here.
func (c *call) applyChecks(direction string, res guardcheck.Result, stopped string) bool {
	for _, o := range res.Outcomes {
		c.hits.addCheck(direction, o.Guardrail, o.Verdict)
		c.h.log.Info("guardrail check", "trace_id", c.ev.TraceID, "direction", direction,
			"guardrail_id", o.Guardrail, "verdict", o.Verdict, "reason", string(o.Reason))
		switch o.Verdict {
		case guardcheck.VerdictBlocked:
			c.raise(stopped)
		case guardcheck.VerdictRedacted:
			c.raise("redacted")
		case guardcheck.VerdictAudit:
			// The content that matched stays: keep it out of the request log.
			c.capture = false
			c.raise("audit")
		case guardcheck.VerdictFailed:
			c.raise("skipped")
		}
	}
	if !res.Stop() {
		return true
	}
	c.capture = false
	c.raise(stopped)
	return false
}

// checkInput runs the input checks over a request body that passed the rules and
// returns the one to use. It writes the error itself when ok is false.
func (c *call) checkInput(body []byte) ([]byte, bool) {
	specs := c.checks.Input
	texts, err := guardrails.Texts(c.ev.Surface, false, body)
	if errors.Is(err, guardrails.ErrNotJSON) {
		c.reject(errInvalidRequest("The request body is not a JSON object."))
		return nil, false
	}
	res := c.h.checker.Run(c.r.Context(), specs, guardcheck.DirRequest, texts, err != nil)
	if !c.applyChecks("input", res, "blocked") {
		if res.Blocked {
			c.reject(errContentBlocked)
		} else {
			c.reject(errCheckInput)
		}
		return nil, false
	}
	// Checks that may act read one document, so that one is forwarded: no
	// duplicate keys for a provider to read differently.
	if err != nil || res.Texts == nil && (c.guard.HasInput() || !acts(specs)) {
		return body, true
	}
	from := texts
	if res.Texts == nil {
		from = nil
	}
	out, err := guardrails.Replace(c.ev.Surface, false, body, from, res.Texts)
	if err != nil {
		c.capture = false
		c.raise("blocked")
		c.reject(errContentBlocked)
		return nil, false
	}
	return out, true
}

// checkOutput runs the output checks over a complete reply that passed the
// rules. It writes the error itself when ok is false.
func (c *call) checkOutput(reply []byte) ([]byte, bool) {
	texts, err := guardrails.Texts(c.ev.Surface, true, reply)
	res := c.h.checker.Run(c.r.Context(), c.checks.Output, guardcheck.DirReply, texts, err != nil)
	if c.applyChecks("output", res, "blocked") {
		if res.Texts == nil {
			return reply, true
		}
		if out, err := guardrails.Replace(c.ev.Surface, true, reply, texts, res.Texts); err == nil {
			return out, true
		}
		// A text that may not change was to be changed.
		c.capture, res.Blocked = false, true
		c.raise("blocked")
	}
	if res.Blocked {
		if out, err := guardrails.Blocked(c.ev.Surface, reply); err == nil {
			return out, true
		}
	}
	c.reject(errCheckOutput)
	return nil, false
}

// checkText is checkOutput for one text that is not a reply body.
func (c *call) checkText(text string) (string, bool) {
	var texts []string
	if strings.TrimSpace(text) != "" {
		texts = []string{text}
	}
	res := c.h.checker.Run(c.r.Context(), c.checks.Output, guardcheck.DirReply, texts, false)
	if !c.applyChecks("output", res, "blocked") {
		if res.Blocked {
			c.reject(errContentBlocked)
		} else {
			c.reject(errCheckOutput)
		}
		return "", false
	}
	if len(res.Texts) == 1 {
		return res.Texts[0], true
	}
	return text, true
}

// watchStream returns the watch of a streamed reply, nil when no check covers
// replies, and what ends it: no check outlives the call of end. stopIdle stops
// the idle timer for the final wait; the next read starts it again. Interim
// checks run one at a time, beside the stream.
func (c *call) watchStream(stopIdle func()) (watch *guardrails.Watch, end func()) {
	specs := c.outputChecks()
	if len(specs) == 0 {
		return nil, func() {}
	}
	var interim []guardcheck.Spec // record-only checks run once, at the end
	watch = &guardrails.Watch{AllowUnreadable: true}
	for _, s := range specs {
		if s.Check.Mode == guardcheck.ModeAct {
			interim = append(interim, s)
			watch.Hold = watch.Hold || s.Check.Hold
			watch.AllowUnreadable = watch.AllowUnreadable && s.Check.OnError == guardcheck.OnErrorAllow
		}
	}
	ctx, cancel := context.WithCancel(c.r.Context())
	run := c.h.checker
	var pending chan guardcheck.Result
	stopped := false
	gone := func() bool { return ctx.Err() != nil || c.ev.Outcome == telemetry.OutcomeClientClosed }
	apply := func(res guardcheck.Result) {
		if gone() {
			c.capture = false
			return
		}
		// A reply already on its way cannot be rewritten: a replacement ends it.
		if res.Texts != nil {
			for i := range res.Outcomes {
				if res.Outcomes[i].Verdict == guardcheck.VerdictRedacted {
					res.Outcomes[i].Verdict = guardcheck.VerdictBlocked
				}
			}
			res.Blocked = true
		}
		if !c.applyChecks("output", res, "terminated") {
			stopped = true
		}
	}
	watch.Check = func(texts []string, final bool) bool {
		if pending != nil {
			if final {
				stopIdle()
				apply(<-pending)
				pending = nil
			} else {
				select {
				case res := <-pending:
					pending = nil
					apply(res)
				default:
				}
			}
		}
		switch {
		case stopped:
			return true
		case gone():
			c.capture = c.capture && !final
		case final:
			stopIdle()
			apply(run.Run(ctx, specs, guardcheck.DirReply, texts, false))
		case texts != nil && pending == nil && len(interim) > 0:
			done := make(chan guardcheck.Result, 1)
			pending = done
			go func() { done <- run.Run(ctx, interim, guardcheck.DirReply, texts, false) }()
		}
		return stopped
	}
	return watch, func() {
		cancel()
		if pending != nil {
			<-pending
			pending = nil
		}
	}
}

// Judge asks model one question as the key keyID, through the whole pipeline:
// its budget, limits and model access apply and it is recorded as usage. body
// is a chat completion request. The error is a guardcheck.Failure.
func (g *Gateway) Judge(ctx context.Context, keyID, _ string, body []byte) (string, error) {
	var timeout time.Duration
	if d, ok := ctx.Deadline(); ok {
		timeout = time.Until(d)
	}
	trace := traceIDFrom(ctx)
	if trace == "" {
		trace = newTraceID()
	}
	rec := &judgeReply{header: http.Header{}}
	_, err := g.chat.pipeline(ctx, rec, JobRequest{Endpoint: "/v1/chat/completions", KeyID: keyID, TraceID: trace,
		Header: http.Header{}, Body: body}, &jobCall{keyID: keyID, source: SourceGuardrail, judge: true, timeout: timeout})
	if err != nil {
		return "", guardcheck.FailOther
	}
	if rec.status != http.StatusOK {
		if rec.status == 0 {
			return "", guardcheck.FailOther
		}
		return "", guardcheck.StatusFailure(rec.status)
	}
	var reply struct {
		Choices []struct {
			Message struct {
				Content   *string           `json:"content"`
				ToolCalls []json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(rec.body.Bytes(), &reply) != nil || len(reply.Choices) != 1 {
		return "", guardcheck.FailAnswer
	}
	if m := reply.Choices[0].Message; m.Content != nil && len(m.ToolCalls) == 0 {
		return *m.Content, nil
	}
	return "", guardcheck.FailAnswer
}

// judgeReply keeps the reply of a judge's call.
type judgeReply struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *judgeReply) Header() http.Header { return r.header }

func (r *judgeReply) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *judgeReply) Write(p []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.body.Write(p)
}
