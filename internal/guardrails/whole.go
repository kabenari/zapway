package guardrails

// Rules that judge a whole reply rather than a piece of its text.

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
)

// reply is the text of one reply, and whether it also calls a tool.
type reply struct {
	text  string
	tools bool
}

// replies are the replies in a response body: one per chat choice, else one.
func replies(surface canonical.Surface, top map[string]any) []reply {
	switch surface {
	case canonical.SurfaceChatCompletions:
		choices, _ := top["choices"].([]any)
		out := make([]reply, 0, len(choices))
		for _, c := range choices {
			choice, _ := c.(map[string]any)
			m, _ := choice["message"].(map[string]any)
			calls, _ := m["tool_calls"].([]any)
			r := reply{tools: len(calls) > 0 || m["function_call"] != nil}
			if s, ok := m["content"].(string); ok {
				r.text = s
			} else {
				r.text = joinText(m["content"], "text")
			}
			out = append(out, r)
		}
		return out
	case canonical.SurfaceMessages:
		blocks, ok := top["content"].([]any)
		if !ok {
			return nil // an error body has no reply
		}
		return []reply{{text: joinText(blocks, "text"), tools: hasType(blocks, "tool_use")}}
	case canonical.SurfaceResponses:
		items, ok := top["output"].([]any)
		// A background reply has no output yet.
		if !ok || len(items) == 0 && (top["status"] == "queued" || top["status"] == "in_progress") {
			return nil
		}
		r := reply{tools: hasType(items, "_call")}
		for _, x := range items {
			if item, _ := x.(map[string]any); item["type"] == "message" {
				r.text += joinText(item["content"], "output_text")
			}
		}
		return []reply{r}
	}
	return nil
}

// joinText joins the "text" of the parts of list that have type typ.
func joinText(list any, typ string) string {
	parts, _ := list.([]any)
	var b strings.Builder
	for _, x := range parts {
		if p, _ := x.(map[string]any); p["type"] == typ {
			s, _ := p["text"].(string)
			b.WriteString(s)
		}
	}
	return b.String()
}

func hasType(list []any, suffix string) bool {
	return slices.ContainsFunc(list, func(x any) bool {
		m, _ := x.(map[string]any)
		t, _ := m["type"].(string)
		return strings.HasSuffix(t, suffix)
	})
}

// valid reports whether a reply passes the whole-reply rules: one that only
// calls tools has nothing to judge.
func (r reply) valid() bool {
	return r.text == "" && r.tools || json.Valid([]byte(strings.TrimSpace(r.text)))
}

// whole applies the whole-reply rules to one reply.
func (w *walker) whole(r reply) {
	for i := range w.rules {
		if rule := &w.rules[i]; rule.whole && !r.valid() {
			w.rep.add(rule, rule.Action, 1)
		}
	}
}

// judge applies the whole-reply rules to choice i of a chat stream, or to the
// one reply (0) of another stream, once its text is complete.
func (s *Stream) judge(i int) {
	if s.terminated || s.passthrough || s.judged[i] || !slices.ContainsFunc(s.rules, func(r Rule) bool { return r.whole }) {
		return
	}
	s.judged[i] = true
	r := reply{tools: s.tools[i]}
	for _, c := range s.channels {
		switch {
		case s.surface == canonical.SurfaceChatCompletions && (c.key.kind != kindContent || c.key.index != i),
			s.surface == canonical.SurfaceMessages && c.key.kind != kindText,
			s.surface == canonical.SurfaceResponses && c.key.kind != "response.output_text":
			continue
		}
		// Too much text to keep is content that cannot be read.
		if c.audit.Len() >= maxAudit {
			if !failOpen(s.rules) {
				s.rep.Failed = true
				s.terminate()
			}
			return
		}
		r.text += c.audit.String()
	}
	w := &walker{rules: s.rules}
	w.whole(r)
	s.took(w)
}
