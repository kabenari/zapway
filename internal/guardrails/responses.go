package guardrails

// The Responses API (WI-33): a reply holds output items, and a stream names
// each piece of text by output item and part. Both get the checks of chat.

import (
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
)

// responsesMeta are the fields of a response object that are settings or
// counters. Every other field, unknown ones included, is content.
var responsesMeta = []string{
	"id", "object", "created_at", "completed_at", "status", "model", "usage", "previous_response_id",
	"store", "tools", "tool_choice", "text", "reasoning", "truncation", "temperature", "top_p",
	"parallel_tool_calls", "max_output_tokens", "max_tool_calls", "service_tier", "top_logprobs",
	"background", "incomplete_details", "include", "prompt_cache_key", "prompt_cache_retention",
	"safety_identifier", "user",
}

func rewrites(rules []Rule) bool {
	return slices.ContainsFunc(rules, func(r Rule) bool { return r.Action != Audit })
}

// dropLogprobs removes every "logprobs" member, which repeats the text token
// by token. It reports whether there was one with content.
func dropLogprobs(v any) bool {
	found := false
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			found = dropLogprobs(x) || found
		}
	case map[string]any:
		if l, ok := t["logprobs"].([]any); ok && len(l) > 0 {
			t["logprobs"], found = []any{}, true
		}
		for _, x := range t {
			found = dropLogprobs(x) || found
		}
	}
	return found
}

// response checks one response object in place.
func (w *walker) response(top map[string]any) {
	if (w.sorted || rewrites(w.rules)) && dropLogprobs(top["output"]) {
		w.changed = true
	}
	w.members(top, responsesMeta)
}

// blockedResponse is top with no output.
func blockedResponse(top map[string]any) map[string]any {
	out := map[string]any{"object": "response", "status": "incomplete",
		"incomplete_details": map[string]any{"reason": "content_filter"}, "output": []any{}}
	for _, k := range []string{"id", "created_at", "model", "usage"} {
		if v, ok := top[k]; ok {
			out[k] = v
		}
	}
	return out
}

// Delta events by their type without ".delta". held ones carry tool arguments,
// which are checked whole.
var (
	responsesText = []string{"response.output_text", "response.refusal", "response.reasoning_summary_text",
		"response.reasoning_text", "response.custom_tool_call_input", "response.code_interpreter_call_code",
		"response.audio.transcript"}
	responsesHeld = []string{"response.function_call_arguments", "response.mcp_call_arguments"}
)

// held reports whether the text of channel k is released only when complete.
func held(k channelKey) bool { return k.kind == kindArgs || slices.Contains(responsesHeld, k.kind) }

// numbered writes one Responses event. Events the filter adds or holds back
// would break the upstream numbering, so every event is numbered anew.
func (s *Stream) numbered(obj map[string]any) {
	typ, _ := obj["type"].(string)
	obj["sequence_number"] = s.seq
	s.seq++
	s.frame(typ, obj)
}

func (s *Stream) responsesEvent(name string, obj map[string]any, raw []byte) {
	typ, _ := obj["type"].(string)
	if typ == "" {
		typ = name
		obj["type"] = typ
	}
	index := number(obj["output_index"])
	part := number(obj["content_index"])
	if v, ok := obj["summary_index"]; ok {
		part = number(v)
	}
	if item, ok := obj["item"].(map[string]any); ok {
		if t, _ := item["type"].(string); strings.HasSuffix(t, "_call") {
			s.tools[0] = true
		}
	}
	if s.responseExtra() {
		delete(obj, "obfuscation")
		if _, ok := obj["logprobs"]; ok {
			obj["logprobs"] = []any{}
		}
		dropLogprobs(obj)
	}
	if kind, ok := strings.CutSuffix(typ, ".delta"); ok {
		text, isText := obj["delta"].(string)
		if !isText || !slices.Contains(responsesText, kind) && !slices.Contains(responsesHeld, kind) {
			s.cannotRead(raw)
			return
		}
		k := channelKey{index: index, kind: kind, tool: part}
		delete(obj, "delta")
		s.channel(k).event = obj
		s.push(k, text)
		return
	}
	switch {
	case typ == "response.output_item.done":
		s.flush(func(k channelKey) bool { return k.index == index })
	case strings.HasSuffix(typ, ".done"):
		s.flush(func(k channelKey) bool { return k.index == index && k.tool == part })
	}
	if s.terminated {
		return
	}
	if resp, ok := obj["response"].(map[string]any); ok {
		s.flush(func(channelKey) bool { return true })
		if s.terminated {
			return
		}
		if id, ok := resp["id"].(string); ok {
			s.id = id
		}
		if m, ok := resp["model"].(string); ok {
			s.model = m
		}
		s.created = resp["created_at"]
		if typ == "response.completed" || typ == "response.incomplete" {
			// The event repeats the reply; one that does not is judged by its deltas.
			if out, _ := resp["output"].([]any); len(out) == 0 {
				s.judge(0)
			} else if !s.judged[0] {
				s.judged[0] = true
				w := &walker{rules: s.rules}
				for _, reply := range replies(canonical.SurfaceResponses, resp) {
					w.whole(reply)
				}
				s.took(w)
			}
			if s.terminated {
				return
			}
		}
		w := &walker{rules: s.rules, note: s.noter()}
		w.response(resp)
		if !s.took(w) {
			return
		}
		if typ == "response.completed" || typ == "response.incomplete" {
			if s.settle(); s.terminated {
				return
			}
		}
		s.numbered(obj)
		return
	}
	if typ == "error" {
		s.flush(func(channelKey) bool { return true })
	}
	if _, ok := s.walk(obj, ""); !ok {
		return
	}
	s.numbered(obj)
}

// stopResponses ends a Responses stream as filtered.
func (s *Stream) stopResponses() {
	created := s.created
	if created == nil {
		created = 0
	}
	s.numbered(map[string]any{"type": "response.incomplete", "response": blockedResponse(map[string]any{
		"id": s.id, "model": s.model, "created_at": created})})
}
