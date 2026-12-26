package dataplane

// What a key may use on /v1/messages beyond the model itself: hosted tools and
// anthropic-beta values. Both are granted through the key's extra_fields, as
// "tool:<type>" and "beta:<name>" without the trailing date.

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/policy"
)

// warnBetas tells the caller that some anthropic-beta values were not forwarded.
const warnBetas = "betas_dropped"

var dateSuffix = regexp.MustCompile(`[-_](\d{8}|\d{4}[-_]\d{2}[-_]\d{2})$`)

func undated(s string) string { return dateSuffix.ReplaceAllString(s, "") }

// clientTools are the typed tools the client runs itself, plus tool search:
// none has a fee of its own.
var clientTools = []string{"custom", "bash", "text_editor", "computer", "memory", "tool_search_tool_regex", "tool_search_tool_bm25"}

// openBetas cannot raise a request's price above the model's. context-1m (long
// context premium), fast mode and the hosted-tool betas are not here.
var openBetas = fields("claude-code", "interleaved-thinking", "fine-grained-tool-streaming",
	"context-management", "prompt-caching", "prompt-caching-scope", "extended-cache-ttl",
	"token-efficient-tools", "token-counting", "tool-examples", "advanced-tool-use", "tool-search-tool",
	"effort", "structured-outputs", "computer-use", "pdfs", "output-128k", "max-tokens",
	"mid-conversation-system", "redact-thinking", "task-budgets")

var errToolShape = errors.New("tools has an unsupported shape")

// deniedTool returns the type of the first tool of a Messages body that the key
// may not use, or "". Keys are matched exactly, as the upstream matches them.
func deniedTool(eff *policy.Effective, body []byte) (string, error) {
	var top struct {
		Tools []map[string]json.RawMessage
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(body, &all); err != nil {
		return "", errToolShape
	}
	if raw, ok := all["tools"]; ok {
		if err := json.Unmarshal(raw, &top.Tools); err != nil {
			return "", errToolShape
		}
	}
	for _, t := range top.Tools {
		var typ string
		if raw, ok := t["type"]; ok {
			if err := json.Unmarshal(raw, &typ); err != nil {
				return "", errToolShape
			}
		}
		if typ == "" || slices.Contains(clientTools, undated(typ)) || eff.AllowsField("tool:"+undated(typ)) {
			continue
		}
		return typ, nil
	}
	return "", nil
}

// toolError words a refusal so that Claude Code recognises the rejected tool
// type and retries without it where it can.
func toolError(typ string) apiError {
	typ = clip(typ, 60)
	return apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "tool_not_allowed",
		Message: "Input tag '" + typ + "' is not allowed for this API key. An administrator can permit it by adding \"tool:" + undated(typ) + "\" to the key's extra_fields."}
}

// allowedBetas filters beta names by what the key may send.
func (c *call) allowedBetas(eff *policy.Effective, names []string) []string {
	var out []string
	dropped := false
	for _, v := range names {
		for b := range strings.SplitSeq(v, ",") {
			b = strings.TrimSpace(b)
			switch {
			case b == "":
			case openBetas[undated(b)], eff.AllowsField("beta:" + undated(b)), eff.AllowsField("beta:*"):
				out = append(out, b)
			default:
				dropped = true
			}
		}
	}
	if dropped && !slices.Contains(c.w.Header().Values(headerWarning), warnBetas) {
		c.w.Header().Add(headerWarning, warnBetas)
	}
	return out
}

// restrictBetas filters the anthropic-beta header in place (h is the gateway's
// copy) and returns body with its anthropic_beta field filtered too.
func (c *call) restrictBetas(eff *policy.Effective, h http.Header, body []byte) ([]byte, error) {
	if v := h.Values("Anthropic-Beta"); len(v) > 0 {
		if kept := c.allowedBetas(eff, v); len(kept) > 0 {
			h.Set("Anthropic-Beta", strings.Join(kept, ","))
		} else {
			h.Del("Anthropic-Beta")
		}
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, err
	}
	raw, ok := all["anthropic_beta"]
	if !ok {
		return body, nil
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil {
		return nil, err
	}
	kept := c.allowedBetas(eff, names)
	if slices.Equal(kept, names) {
		return body, nil
	}
	return setField(body, "anthropic_beta", append([]string{}, kept...))
}

// minThinkingBudget is the smallest budget_tokens Claude accepts.
const minThinkingBudget = 1024

// clampThinking keeps thinking.budget_tokens below a clamped max_tokens, which
// the upstream requires.
func clampThinking(body []byte, limit int) ([]byte, error) {
	var all, thinking map[string]json.RawMessage
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, err
	}
	if json.Unmarshal(all["thinking"], &thinking) != nil {
		return body, nil // absent, or not an object: the upstream judges it
	}
	var budget int
	if json.Unmarshal(thinking["budget_tokens"], &budget) != nil || budget < limit {
		return body, nil
	}
	if limit <= minThinkingBudget {
		return setField(body, "thinking", map[string]string{"type": "disabled"})
	}
	n, err := json.Marshal(limit - 1)
	if err != nil {
		return nil, err
	}
	thinking["budget_tokens"] = n
	return setField(body, "thinking", thinking)
}
