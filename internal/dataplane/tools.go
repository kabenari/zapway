package dataplane

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/snapshot"
)

// Refusals of BeginTool and ToolUse.
var (
	// ErrToolPolicy means the key's policy is unreadable or states no limits.
	ErrToolPolicy = errors.New("dataplane: the key's policy does not allow requests")
	// ErrToolRateLimited means the key is over its rate or parallel limit.
	ErrToolRateLimited = errors.New("dataplane: the key is over its rate limit")
	// ErrToolMetadata means required request metadata is missing or malformed.
	ErrToolMetadata = errors.New("dataplane: required metadata is missing or invalid")
	// ErrToolBlocked means a guardrail blocked the text or could not read it.
	ErrToolBlocked = errors.New("dataplane: blocked by a guardrail")
)

// HandleRoot adds a route outside /v1/, behind the data plane's middleware.
// Call it before serving.
func (g *Gateway) HandleRoot(pattern string, h http.HandlerFunc) {
	g.mux.Handle(pattern, g.wrap(h))
}

// MCPServers returns the servers the key may use, from the current snapshot.
func (g *Gateway) MCPServers(keyID string) []*snapshot.MCPServer {
	return g.chat.snaps.Current().MCPServers(keyID)
}

// ToolUse is one admitted tool call. Call Done exactly once.
type ToolUse struct {
	g       *Gateway
	guard   *guardrails.Set
	checks  *guardcheck.Checks
	release func()
	hits    hitSet
}

// BeginTool admits a tool call of a key: it must be usable, state its limits,
// carry the required metadata and be under its parallel and request-rate
// limits. A tool call costs no money, so budgets are not reserved.
func (g *Gateway) BeginTool(keyID, metadata string) (*ToolUse, error) {
	h := g.chat
	snap := h.snaps.Current()
	key, ok := liveKey(snap, keyID, h.now())
	if !ok || key.Paused {
		return nil, ErrKeyInactive
	}
	eff, err := h.policy.Resolve(snap, key)
	if err != nil || !eff.Complete() {
		return nil, ErrToolPolicy
	}
	tags, err := parseMetadata(metadata)
	if err != nil || eff.CheckMetadata(tags) != nil {
		return nil, ErrToolMetadata
	}
	release, err := h.adm.Acquire(key.ID, eff.MaxParallel())
	if err != nil {
		return nil, ErrToolRateLimited
	}
	ticket, err := h.adm.Admit(policy.AdmitRequest{Snap: snap, Key: key, Eff: eff, NoOutput: true, RateOnly: true})
	if err != nil {
		release()
		return nil, ErrToolRateLimited
	}
	return &ToolUse{g: g, guard: eff.Guardrails(), checks: eff.RunChecks(), release: func() { ticket.Settle(0, 0); release() }}, nil
}

// Done ends the call.
func (u *ToolUse) Done() {
	u.hits.count(u.g.chat.guardHits, "")
	u.release()
}

// Arguments runs the input guardrails over a call's arguments, a JSON object,
// and returns what may be sent to the server.
func (u *ToolUse) Arguments(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	return u.check(ctx, raw, false)
}

// Result runs the output guardrails over a server's result, a JSON object, and
// returns what may be sent to the client.
func (u *ToolUse) Result(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	return u.check(ctx, raw, true)
}

// check presents raw to the guardrails as the arguments of a chat tool call, so
// they read it string by string and a redaction cannot break the document.
func (u *ToolUse) check(ctx context.Context, raw json.RawMessage, output bool) (json.RawMessage, error) {
	guard := u.guard.Fragments()
	rules := !output && guard.HasInput() || output && guard.HasOutput()
	var specs []guardcheck.Spec
	if u.checks != nil {
		if specs = u.checks.Input; output {
			specs = u.checks.Output
		}
	}
	if !rules && len(specs) == 0 {
		return raw, nil
	}
	message := map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
		"id": "mcp", "type": "function", "function": map[string]any{"name": "mcp", "arguments": string(raw)},
	}}}
	doc := map[string]any{"messages": []any{message}}
	if output {
		doc = map[string]any{"choices": []any{map[string]any{"index": 0, "message": message}}}
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	if rules {
		var rep guardrails.Report
		if output {
			body, rep, err = guard.Output(canonical.SurfaceChatCompletions, body)
			u.hits.add("output", rep)
		} else {
			body, rep, err = guard.Input(canonical.SurfaceChatCompletions, body)
			u.hits.add("input", rep)
		}
		for _, hit := range rep.Hits {
			u.g.chat.log.InfoContext(ctx, "guardrail", "trace_id", traceIDFrom(ctx), "direction", "mcp",
				"rule", hit.Rule, "action", string(hit.Action), "matches", hit.Count)
		}
		if err != nil || rep.Has(guardrails.Block) || rep.Failed {
			return nil, ErrToolBlocked
		}
	}
	if len(specs) > 0 {
		if body, err = u.outside(ctx, specs, output, body); err != nil {
			return nil, err
		}
	}
	var out struct {
		Messages []toolMessage `json:"messages"`
		Choices  []struct {
			Message toolMessage `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, ErrToolBlocked
	}
	var m toolMessage
	switch {
	case output && len(out.Choices) == 1:
		m = out.Choices[0].Message
	case !output && len(out.Messages) == 1:
		m = out.Messages[0]
	}
	if len(m.ToolCalls) != 1 || !json.Valid([]byte(m.ToolCalls[0].Function.Arguments)) {
		return nil, ErrToolBlocked
	}
	return json.RawMessage(m.ToolCalls[0].Function.Arguments), nil
}

// outside runs the outside checks over the document of a tool call.
func (u *ToolUse) outside(ctx context.Context, specs []guardcheck.Spec, output bool, body []byte) ([]byte, error) {
	direction, dir := "input", guardcheck.DirRequest
	if output {
		direction, dir = "output", guardcheck.DirReply
	}
	texts, err := guardrails.Texts(canonical.SurfaceChatCompletions, output, body)
	res := u.g.chat.checker.Run(ctx, specs, dir, texts, err != nil)
	for _, o := range res.Outcomes {
		u.hits.addCheck(direction, o.Guardrail, o.Verdict)
		u.g.chat.log.InfoContext(ctx, "guardrail check", "trace_id", traceIDFrom(ctx), "direction", "mcp",
			"guardrail_id", o.Guardrail, "verdict", o.Verdict, "reason", string(o.Reason))
	}
	if res.Stop() {
		return nil, ErrToolBlocked
	}
	if res.Texts == nil {
		return body, nil
	}
	if body, err = guardrails.Replace(canonical.SurfaceChatCompletions, output, body, texts, res.Texts); err != nil {
		return nil, ErrToolBlocked
	}
	return body, nil
}

type toolMessage struct {
	ToolCalls []struct {
		Function struct {
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}
