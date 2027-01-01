package guardrails

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
)

// Errors of Input and Output. Both mean the content must not go on.
var (
	// ErrNotJSON means the body is not one JSON object.
	ErrNotJSON = errors.New("guardrails: the body is not a JSON object")
	// ErrUnreadable means a rule cannot read the content and does not allow that.
	ErrUnreadable = errors.New("guardrails: the content cannot be read")
)

// walker applies the rules of one direction to a decoded JSON value.
type walker struct {
	rules   []Rule
	rep     Report
	bytes   int // text seen, for max_tokens
	changed bool

	// Set only by Texts, Replace and a watched stream. sorted gives a fixed
	// order, note is told every string and swap returns its replacement.
	sorted bool
	note   func(string)
	swap   map[string]string
	fixed  bool // swap: a string that may not change was to be changed
}

// check runs the rules on one piece of text and returns it, redacted. When
// fixed is true the text cannot be changed, so a match to redact blocks.
func (w *walker) check(s string, fixed bool) string {
	w.bytes += len(s)
	if w.note != nil {
		w.note(s)
	}
	if to, ok := w.swap[s]; ok && to != s {
		if fixed {
			w.fixed = true
			return s
		}
		w.changed = true
		return to
	}
	for i := range w.rules {
		r := &w.rules[i]
		if r.Action == Redact {
			continue
		}
		for _, f := range r.find {
			if n := len(f.spans(s)); n > 0 {
				w.rep.add(r, r.Action, n)
			}
		}
	}
	spans := redactions(w.rules, s, &w.rep)
	if len(spans) == 0 {
		return s
	}
	if fixed {
		for i := range w.rules {
			if r := &w.rules[i]; r.Action == Redact && slices.ContainsFunc(r.find, func(f finder) bool { return len(f.spans(s)) > 0 }) {
				w.rep.add(r, Block, 0)
			}
		}
		return s
	}
	w.changed = true
	return apply(s, 0, len(s), spans, false)
}

// sizes applies the max_tokens rules to all the text seen.
func (w *walker) sizes() {
	tokens := (w.bytes*10 + 34) / 35
	for i := range w.rules {
		if r := &w.rules[i]; r.limit > 0 && tokens > r.limit {
			w.rep.add(r, r.Action, 1)
		}
	}
}

// skipped reports whether a string under key is structure rather than content:
// an enum, an opaque provider token or an encoded file.
func skipped(parent string, obj map[string]any, key, val string) bool {
	switch key {
	case "type", "role", "signature", "encrypted_content", "media_type",
		// Ids pair a tool call with its result; a rewrite would break that.
		"id", "tool_use_id", "tool_call_id", "call_id", "item_id", "previous_response_id", "approval_request_id":
		return true
	case "status":
		t, _ := obj["type"].(string)
		return t != ""
	case "partial_image_b64":
		return true
	case "result":
		t, _ := obj["type"].(string)
		return t == "image_generation_call"
	case "data":
		t, _ := obj["type"].(string)
		return t == "base64" || t == "redacted_thinking" || parent == "input_audio"
	case "url", "image_url", "file_data":
		return strings.HasPrefix(val, "data:")
	}
	return false
}

// value walks v, found under key. free is true inside a tool's own data, where
// every string, number and key is content.
func (w *walker) value(v any, key string, free bool) any {
	switch t := v.(type) {
	case string:
		if key == "arguments" {
			if out, ok := w.arguments(t); ok {
				return out
			}
		}
		return w.check(t, false)
	case json.Number:
		// Outside tool data a number is a parameter, not content.
		if !free {
			return t
		}
		if out := w.check(t.String(), false); out != t.String() {
			return out
		}
		return t
	case []any:
		for i := range t {
			t[i] = w.value(t[i], key, free)
		}
		return t
	case map[string]any:
		w.object(t, key, free)
		return t
	}
	return v
}

func (w *walker) object(t map[string]any, parent string, free bool) {
	typ, _ := t["type"].(string)
	if w.sorted {
		for _, k := range slices.Sorted(maps.Keys(t)) {
			w.member(t, k, t[k], typ, parent, free)
		}
		return
	}
	for k, v := range t {
		w.member(t, k, v, typ, parent, free)
	}
}

// member checks one member of the object t, whose type is typ.
func (w *walker) member(t map[string]any, k string, v any, typ, parent string, free bool) {
	if free {
		w.check(k, true)
		t[k] = w.value(v, k, true)
		return
	}
	if s, ok := v.(string); ok {
		if skipped(parent, t, k, s) {
			return
		}
		// Changing signed thinking would break its signature.
		if k == "thinking" && typ == "thinking" && t["signature"] != nil && t["signature"] != "" {
			w.check(s, true)
			return
		}
	}
	t[k] = w.value(v, k, k == "input" && strings.HasSuffix(typ, "tool_use"))
}

// arguments checks a tool call's arguments as the JSON they hold, so escapes
// cannot hide a match and a redaction cannot break the document.
func (w *walker) arguments(s string) (string, bool) {
	v, err := decode([]byte(s))
	if err != nil {
		return "", false
	}
	switch v.(type) {
	case map[string]any, []any:
	default:
		return "", false
	}
	before := w.changed
	w.changed = false
	v = w.value(v, "", true)
	changed := w.changed
	w.changed = before || changed
	if !changed {
		return s, true
	}
	out, err := encode(v)
	if err != nil {
		return "", false
	}
	return string(out), true
}

// decode reads exactly one JSON value, keeping numbers as written.
func decode(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, ErrNotJSON
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, ErrNotJSON
	}
	return v, nil
}

func encode(v any) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(out.Bytes(), "\n"), nil
}

// Input checks a request body of surface s and returns the body to use from
// here on: redacted, and re-encoded so that the checked document is the one
// forwarded (no duplicate keys). A Block hit means the request must be refused.
func (s *Set) Input(surface canonical.Surface, body []byte) ([]byte, Report, error) {
	if !s.HasInput() {
		return body, Report{}, nil
	}
	v, err := decode(body)
	if err != nil {
		return nil, Report{}, err
	}
	top, ok := v.(map[string]any)
	if !ok {
		return nil, Report{}, ErrNotJSON
	}
	// Token ids are text the rules cannot read.
	if surface == canonical.SurfaceEmbeddings && hasNumber(top["input"]) {
		if !failOpen(s.in) {
			return nil, Report{}, ErrUnreadable
		}
		return body, Report{Skipped: true}, nil
	}
	w := &walker{rules: s.in}
	w.request(top)
	w.sizes()
	out, err := encode(top)
	if err != nil {
		return nil, Report{}, ErrNotJSON
	}
	return out, w.rep, nil
}

func hasNumber(v any) bool {
	switch t := v.(type) {
	case json.Number:
		return true
	case []any:
		return slices.ContainsFunc(t, hasNumber)
	}
	return false
}

// Output checks a complete reply of surface s. A Block hit returns a reply with
// no content that says the filter stopped it.
func (s *Set) Output(surface canonical.Surface, body []byte) ([]byte, Report, error) {
	if !s.HasOutput() {
		return body, Report{}, nil
	}
	unreadable := func() ([]byte, Report, error) {
		if failOpen(s.out) {
			return body, Report{Skipped: true}, nil
		}
		return nil, Report{}, ErrUnreadable
	}
	v, err := decode(body)
	top, ok := v.(map[string]any)
	if err != nil || !ok {
		return unreadable()
	}
	w := &walker{rules: s.out}
	// Judged before any redaction, as a stream is.
	for _, reply := range replies(surface, top) {
		w.whole(reply)
	}
	if !w.reply(surface, top) {
		return unreadable()
	}
	w.sizes()
	if w.rep.Has(Block) {
		out, err := encode(blocked(surface, top))
		if err != nil {
			return unreadable()
		}
		return out, w.rep, nil
	}
	if !w.changed {
		return body, w.rep, nil
	}
	out, err := encode(top)
	if err != nil {
		return unreadable()
	}
	return out, w.rep, nil
}

// request checks the members of a request body.
func (w *walker) request(top map[string]any) {
	check := func(k string, x any) {
		if k == "model" {
			return
		}
		if str, ok := x.(string); !ok || !skipped("", top, k, str) {
			top[k] = w.value(x, k, false)
		}
	}
	if w.sorted {
		for _, k := range slices.Sorted(maps.Keys(top)) {
			check(k, top[k])
		}
		return
	}
	for k, x := range top {
		check(k, x)
	}
}

// reply checks the content of a response body. It reports false when the body
// does not have a shape that can be read.
func (w *walker) reply(surface canonical.Surface, top map[string]any) bool {
	// Log probabilities repeat the text token by token.
	rewrite := w.sorted || rewrites(w.rules)
	var meta []string
	switch surface {
	case canonical.SurfaceChatCompletions:
		meta = []string{"id", "object", "created", "model", "usage", "system_fingerprint", "service_tier", "choices"}
		choices, ok := top["choices"].([]any)
		if !ok && top["choices"] != nil {
			return false
		}
		for _, c := range choices {
			choice, ok := c.(map[string]any)
			if !ok {
				return false
			}
			if choice["logprobs"] != nil && rewrite {
				delete(choice, "logprobs")
				w.changed = true
			}
			w.members(choice, []string{"index", "finish_reason", "logprobs"})
		}
	case canonical.SurfaceMessages:
		meta = []string{"id", "type", "role", "model", "usage", "stop_reason"}
	case canonical.SurfaceResponses:
		w.response(top)
		return true
	default:
		return false
	}
	w.members(top, meta)
	return true
}

// members checks every member of m but those skip names.
func (w *walker) members(m map[string]any, skip []string) {
	if w.sorted {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if !slices.Contains(skip, k) {
				m[k] = w.value(m[k], k, false)
			}
		}
		return
	}
	for k, x := range m {
		if !slices.Contains(skip, k) {
			m[k] = w.value(x, k, false)
		}
	}
}

// Blocked is a response body of surface s with its content taken out and a
// finish reason that says the filter stopped it.
func Blocked(surface canonical.Surface, body []byte) ([]byte, error) {
	v, err := decode(body)
	top, ok := v.(map[string]any)
	if err != nil || !ok {
		return nil, ErrNotJSON
	}
	return encode(blocked(surface, top))
}

// blocked is top with every content field replaced.
func blocked(surface canonical.Surface, top map[string]any) map[string]any {
	if surface == canonical.SurfaceResponses {
		return blockedResponse(top)
	}
	out := map[string]any{}
	for _, k := range []string{"id", "object", "created", "model", "usage", "type", "role"} {
		if v, ok := top[k]; ok {
			out[k] = v
		}
	}
	if surface == canonical.SurfaceMessages {
		out["content"], out["stop_reason"], out["stop_sequence"] = []any{}, "refusal", nil
		return out
	}
	choices, _ := top["choices"].([]any)
	list := make([]any, 0, len(choices))
	for _, c := range choices {
		choice, _ := c.(map[string]any)
		list = append(list, map[string]any{"index": choice["index"], "finish_reason": string(canonical.FinishContentFilter),
			"message": map[string]any{"role": "assistant", "content": nil}})
	}
	out["choices"] = list
	return out
}
