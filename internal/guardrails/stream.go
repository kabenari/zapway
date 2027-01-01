package guardrails

// The stream filter (D4). It reads the SSE bytes on their way to the client,
// keeps the last window characters of text unreleased so a match split across
// chunks is still seen whole, and ends the stream when a rule blocks.

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/canonical"
)

const (
	// window is how many characters of text stay unreleased (D4).
	window = 256
	// lookbehind is how much released text is kept so that boundaries and
	// anchors still see what came before.
	lookbehind = 1024
	// A match cut by lookbehind keeps its first spanHead bytes, so that the rest
	// of it is still found, and at least spanTail of its end, for a closing mark.
	spanHead = 64
	spanTail = 64

	maxEvent = 16 << 20 // one unfinished event
	maxHeld  = 8 << 20  // tool arguments, or a whole stream under buffer: full
	maxAudit = 4 << 20  // text kept per channel for audit rules
)

const (
	kindContent   = "content"           // chat
	kindReasoning = "reasoning_content" // chat
	kindText      = "text"              // messages
	kindThinking  = "thinking"          // messages
	kindArgs      = "args"              // tool call arguments, held whole
)

type channelKey struct {
	index int // chat choice, or messages content block
	kind  string
	tool  int // chat tool call index
}

type channel struct {
	key       channelKey
	ctx, pend string
	audit     strings.Builder
	sent      strings.Builder // released text, for a Watch
	masked    bool            // the last thing released was the mask of a span still open
	event     map[string]any  // Responses: the last delta event, without its delta
}

// Stream filters one streamed reply. It is not safe for concurrent use.
type Stream struct {
	surface canonical.Surface
	rules   []Rule
	full    bool // release nothing until the stream has ended
	watched

	in       []byte // an unfinished event, or everything under full
	channels []*channel
	rep      Report
	text     int // bytes of model text seen
	args     int // bytes of tool arguments held

	terminated, passthrough, audited bool

	id, model string
	created   any
	choices   map[int]bool // chat: seen, true once finished
	tools     map[int]bool // choices (chat) or the reply (0) that call a tool
	judged    map[int]bool // choices or replies the whole-reply rules have seen
	open      []int        // messages: open content blocks
	started   bool         // messages: message_start went out
	seq       int          // responses: the next sequence_number
	out       bytes.Buffer
}

// Terminated reports whether the filter ended the reply. Nothing written
// afterwards is passed on.
func (s *Stream) Terminated() bool { return s.terminated }

// Report is the verdict so far.
func (s *Stream) Report() Report { return s.rep }

func (s *Stream) take() []byte {
	out := bytes.Clone(s.out.Bytes())
	s.out.Reset()
	return out
}

// Write takes the next bytes of the reply and returns what may be sent.
func (s *Stream) Write(p []byte) []byte {
	if s.terminated {
		return nil
	}
	if s.passthrough {
		return p
	}
	s.in = append(s.in, p...)
	if s.full {
		if len(s.in) > maxHeld {
			s.cannotRead(nil)
		}
		return s.take()
	}
	s.consume()
	if !s.terminated && len(s.in) > maxEvent {
		s.cannotRead(nil)
	}
	s.poll()
	return s.take()
}

// Close checks and returns whatever is still held. An unfinished event is
// dropped: no client could have used it.
func (s *Stream) Close() []byte {
	if s.terminated || s.passthrough || s.closed {
		return nil
	}
	s.closed = true
	if s.full {
		s.closeFull()
	} else {
		s.in = nil
		s.flush(func(channelKey) bool { return true })
		s.audit()
		s.settle()
	}
	return s.take()
}

// closeFull runs the whole stream through the filter and sends the result only
// if nothing blocked.
func (s *Stream) closeFull() {
	run := *s
	run.quiet = true
	run.full, run.choices, run.tools, run.judged = false, map[int]bool{}, map[int]bool{}, map[int]bool{}
	run.consume()
	if !run.terminated && !run.passthrough {
		run.in = nil
		run.flush(func(channelKey) bool { return true })
		// A reply that never said it finished is judged before any of it goes out.
		for _, i := range slices.Sorted(maps.Keys(run.choices)) {
			run.judge(i)
		}
		if run.surface != canonical.SurfaceChatCompletions && len(run.channels) > 0 {
			run.judge(0)
		}
		run.audit()
	}
	s.rep, s.in = run.rep, nil
	s.channels, s.extra, s.bytes = run.channels, run.extra, run.bytes
	if !run.terminated {
		// The final check of a held reply comes before any of it goes out.
		if s.watch == nil || run.passthrough || !s.watch.Check(s.texts(), true) {
			s.out.Write(run.out.Bytes())
			return
		}
		s.channels = nil
	}
	s.terminated = true
	s.id, s.model, s.created, s.text = run.id, run.model, run.created, run.text
	for i := range run.choices {
		s.choices[i] = false
	}
	s.stop()
}

// consume handles every complete event in the buffer.
func (s *Stream) consume() {
	for !s.terminated && !s.passthrough {
		end := eventEnd(s.in)
		if end < 0 {
			return
		}
		ev := s.in[:end]
		s.in = s.in[end:]
		s.event(ev)
	}
}

// eventEnd is the length of the first complete event of b, or -1.
func eventEnd(b []byte) int {
	for at := 0; ; {
		i := bytes.IndexByte(b[at:], '\n')
		if i < 0 {
			return -1
		}
		line := bytes.TrimRight(b[at:at+i], "\r")
		at += i + 1
		if len(line) == 0 {
			return at
		}
	}
}

// cannotRead handles content no rule can check: it goes out unchecked if every
// rule allows that, and ends the stream otherwise.
func (s *Stream) cannotRead(ev []byte) {
	if s.mayPass() {
		s.rep.Skipped = true
		s.flush(func(channelKey) bool { return true })
		s.passthrough = true
		s.out.Write(ev)
		s.out.Write(s.in)
		s.in = nil
		return
	}
	s.rep.Failed = true
	s.terminate()
}

func (s *Stream) terminate() {
	if s.terminated {
		return
	}
	s.terminated = true
	s.audit()
	s.channels, s.in = nil, nil
	s.stop()
}

// stop writes the frames that end a reply as filtered.
func (s *Stream) stop() {
	if s.surface == canonical.SurfaceResponses {
		s.stopResponses()
		return
	}
	if s.surface == canonical.SurfaceMessages {
		if !s.started {
			s.started = true
			s.frame("message_start", map[string]any{"type": "message_start", "message": map[string]any{
				"id": s.id, "type": "message", "role": "assistant", "model": s.model, "content": []any{},
				"stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 0, "output_tokens": 0}}})
		}
		for _, i := range s.open {
			s.frame("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
		}
		s.open = nil
		s.frame("message_delta", map[string]any{"type": "message_delta",
			"delta": map[string]any{"stop_reason": "refusal", "stop_sequence": nil},
			"usage": map[string]int{"output_tokens": (s.text*10 + 34) / 35}})
		s.frame("message_stop", map[string]any{"type": "message_stop"})
		return
	}
	var open []int
	for i, finished := range s.choices {
		if !finished {
			open = append(open, i)
		}
	}
	if len(s.choices) == 0 {
		open = []int{0}
	}
	slices.Sort(open)
	for _, i := range open {
		s.chunk(i, map[string]any{}, string(canonical.FinishContentFilter))
	}
}

// audit runs the audit rules over the whole text of the reply, once.
func (s *Stream) audit() {
	if s.audited {
		return
	}
	s.audited = true
	for i := range s.rules {
		r := &s.rules[i]
		if r.Action != Audit {
			continue
		}
		if r.limit > 0 && (s.text*10+34)/35 > r.limit {
			s.rep.add(r, Audit, 1)
		}
		for _, c := range s.channels {
			for _, f := range r.find {
				if n := len(f.spans(c.audit.String())); n > 0 {
					s.rep.add(r, Audit, n)
				}
			}
		}
	}
}

func (s *Stream) frame(name string, data any) {
	b, err := encode(data)
	if err != nil {
		return // maps of decoded JSON values always encode
	}
	if name != "" {
		s.out.WriteString("event: " + name + "\n")
	}
	s.out.WriteString("data: ")
	s.out.Write(b)
	s.out.WriteString("\n\n")
}

func (s *Stream) chunk(index int, delta map[string]any, finish any) {
	created := s.created
	if created == nil {
		created = 0
	}
	s.frame("", map[string]any{"id": s.id, "object": "chat.completion.chunk", "created": created, "model": s.model,
		"choices": []any{map[string]any{"index": index, "delta": delta, "finish_reason": finish}}})
}

// emit writes released text of channel k as a delta event.
func (s *Stream) emit(k channelKey, text string) {
	if text == "" {
		return
	}
	s.collect(k, text)
	switch {
	case s.surface == canonical.SurfaceResponses:
		ev := maps.Clone(s.channel(k).event)
		ev["delta"] = text
		s.numbered(ev)
	case s.surface == canonical.SurfaceMessages:
		field, typ := "text", "text_delta"
		switch k.kind {
		case kindThinking:
			field, typ = "thinking", "thinking_delta"
		case kindArgs:
			field, typ = "partial_json", "input_json_delta"
		}
		s.frame("content_block_delta", map[string]any{"type": "content_block_delta", "index": k.index,
			"delta": map[string]any{"type": typ, field: text}})
	case k.kind == kindArgs:
		s.chunk(k.index, map[string]any{"tool_calls": []any{map[string]any{"index": k.tool,
			"function": map[string]any{"arguments": text}}}}, nil)
	default:
		s.chunk(k.index, map[string]any{k.kind: text}, nil)
	}
}

func (s *Stream) channel(k channelKey) *channel {
	for _, c := range s.channels {
		if c.key == k {
			return c
		}
	}
	c := &channel{key: k}
	s.channels = append(s.channels, c)
	return c
}

// push adds model text to a channel and releases what is now safe.
func (s *Stream) push(k channelKey, text string) {
	if s.terminated || s.passthrough || text == "" {
		return
	}
	c := s.channel(k)
	c.pend += text
	s.text += len(text)
	for i := range s.rules {
		if r := &s.rules[i]; r.Action == Block && r.limit > 0 && (s.text*10+34)/35 > r.limit {
			s.rep.add(r, Block, 1)
			s.terminate()
			return
		}
	}
	if held(k) {
		if s.args += len(text); s.args > maxHeld {
			s.cannotRead(nil)
		}
		return
	}
	if c.audit.Len() < maxAudit {
		c.audit.WriteString(text)
	}
	if !s.blocks(c, false) {
		s.release(c, false)
	}
}

// blocks applies the block rules to a text channel. A match at the very end of
// unfinished text is not decided yet: more text may break its word boundary.
func (s *Stream) blocks(c *channel, final bool) bool {
	all := c.ctx + c.pend
	for i := range s.rules {
		r := &s.rules[i]
		if r.Action != Block {
			continue
		}
		for _, f := range r.find {
			for _, m := range f.spans(all) {
				if m[1] > len(c.ctx) && (final || m[1] < len(all)) {
					s.rep.add(r, Block, 1)
					s.terminate()
					return true
				}
			}
		}
	}
	return false
}

// release sends the text of c that lies before the window, or all of it when
// final, redacted. A match is never cut in two.
func (s *Stream) release(c *channel, final bool) {
	all, from := c.ctx+c.pend, len(c.ctx)
	cut := len(all)
	// With no rules there is no match to wait for.
	if !final && len(s.rules) > 0 {
		for n := 0; n < window && cut > from; n++ {
			_, size := utf8.DecodeLastRuneInString(all[:cut])
			cut -= size
		}
	}
	if cut <= from {
		return
	}
	spans := redactions(s.rules, all, nil)
	for _, sp := range spans {
		if sp.start >= cut || sp.end <= cut {
			continue
		}
		// A match that can still be held whole waits; a longer one goes out now.
		if sp.start > from && utf8.RuneCountInString(all[sp.start:sp.end]) <= window {
			cut = sp.start
		} else {
			cut = sp.end
		}
	}
	if cut <= from {
		return
	}
	for i := range s.rules {
		r := &s.rules[i]
		if r.Action != Redact {
			continue
		}
		for _, f := range r.find {
			for _, m := range f.spans(all) {
				if m[0] < cut && m[1] > from && (!c.masked || m[0] >= from) {
					s.rep.add(r, Redact, 1)
				}
			}
		}
	}
	s.emit(c.key, apply(all, from, cut, spans, c.masked))
	c.masked = slices.ContainsFunc(spans, func(sp span) bool { return sp.start < cut && sp.end >= cut })
	c.ctx, c.pend = released(all, cut, spans), all[cut:]
}

// released is what is kept of all[:cut]: its last lookbehind bytes, and the
// start of a match that reaches further back than that.
func released(all string, cut int, spans []span) string {
	keep := max(cut-lookbehind, 0)
	for keep < cut && !utf8.RuneStart(all[keep]) {
		keep++
	}
	i := slices.IndexFunc(spans, func(sp span) bool { return sp.start < keep && sp.end > keep })
	if i >= 0 {
		keep = runeStart(all, max(min(keep, spans[i].end-spanTail), spans[i].start))
	}
	// What is kept must not begin with what only a line start may begin with,
	// or a fence in the middle of a line would look like one that opens a block.
	for n := 0; n < lookbehind && keep > 0 && keep < len(all) && all[keep-1] != '\n' && strings.IndexByte(" \t`~", all[keep]) >= 0; n++ {
		keep = runeStart(all, keep-1)
	}
	if i < 0 || keep <= spans[i].start {
		return all[keep:cut]
	}
	start := spans[i].start
	return all[start:runeStart(all, min(start+spanHead, keep))] + all[keep:cut]
}

// runeStart is the start of the rune at i.
func runeStart(s string, i int) int {
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

// flush releases everything held on the channels that match: their block,
// message or choice is over.
func (s *Stream) flush(match func(channelKey) bool) {
	for _, c := range s.channels {
		if s.terminated {
			return
		}
		if c.pend == "" || !match(c.key) {
			continue
		}
		if !held(c.key) {
			if !s.blocks(c, true) {
				s.release(c, true)
			}
			continue
		}
		w := &walker{rules: s.rules}
		args, _ := w.value(c.pend, "arguments", false).(string)
		for _, h := range w.rep.Hits {
			i := slices.IndexFunc(s.rules, func(r Rule) bool { return r.ID == h.Rule })
			s.rep.add(&s.rules[i], h.Action, h.Count)
		}
		if w.rep.Has(Block) {
			s.terminate()
			return
		}
		c.pend = ""
		s.emit(c.key, args)
	}
}

// walk checks a part of an event that is not a text delta. It reports false
// when the stream was ended by it.
func (s *Stream) walk(v any, key string) (any, bool) {
	w := &walker{rules: s.rules, note: s.noter()}
	v = w.value(v, key, false)
	if !s.took(w) {
		return nil, false
	}
	return v, true
}

// took records what w matched. It reports false when the stream was ended.
func (s *Stream) took(w *walker) bool {
	for _, h := range w.rep.Hits {
		i := slices.IndexFunc(s.rules, func(r Rule) bool { return r.ID == h.Rule })
		s.rep.add(&s.rules[i], h.Action, h.Count)
	}
	if w.rep.Has(Block) {
		s.terminate()
		return false
	}
	return true
}

func (s *Stream) event(raw []byte) {
	var data []byte
	name := ""
	for line := range bytes.Lines(raw) {
		line = bytes.TrimRight(line, "\r\n")
		if v, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if data != nil {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(v, []byte(" "))...)
		} else if v, ok := bytes.CutPrefix(line, []byte("event:")); ok {
			name = string(bytes.TrimSpace(v))
		}
	}
	switch {
	case data == nil: // a comment or a bare event name
		s.out.Write(raw)
		return
	case string(data) == "[DONE]":
		s.flush(func(channelKey) bool { return true })
		for _, i := range slices.Sorted(maps.Keys(s.choices)) {
			s.judge(i)
		}
		s.settle()
		if !s.terminated {
			s.out.Write(raw)
		}
		return
	}
	v, err := decode(data)
	obj, ok := v.(map[string]any)
	if err != nil || !ok {
		s.cannotRead(raw)
		return
	}
	if s.surface == canonical.SurfaceMessages {
		s.messagesEvent(name, obj)
		return
	}
	if s.surface == canonical.SurfaceResponses {
		s.responsesEvent(name, obj, raw)
		return
	}
	if s.surface != canonical.SurfaceChatCompletions {
		s.cannotRead(raw)
		return
	}
	s.chatEvent(obj, raw)
}

func number(v any) int {
	n, _ := v.(json.Number)
	i, _ := n.Int64()
	return int(i)
}

func (s *Stream) chatEvent(obj map[string]any, raw []byte) {
	if e, ok := obj["error"]; ok {
		s.flush(func(channelKey) bool { return true })
		if v, ok := s.walk(e, "error"); ok {
			obj["error"] = v
			s.frame("", obj)
		}
		return
	}
	choices, ok := obj["choices"].([]any)
	if !ok {
		s.cannotRead(raw)
		return
	}
	if id, ok := obj["id"].(string); ok {
		s.id = id
	}
	if m, ok := obj["model"].(string); ok {
		s.model = m
	}
	s.created = obj["created"]

	type text struct {
		k channelKey
		s string
	}
	var texts []text
	var finished []int
	keep := len(choices) == 0 // the usage chunk
	for _, x := range choices {
		choice, ok := x.(map[string]any)
		delta, isObj := choice["delta"].(map[string]any)
		if !ok || !isObj {
			s.cannotRead(raw)
			return
		}
		i := number(choice["index"])
		if _, seen := s.choices[i]; !seen {
			s.choices[i] = false
		}
		for _, kind := range []string{kindReasoning, kindContent} {
			if t, ok := delta[kind].(string); ok {
				texts = append(texts, text{channelKey{index: i, kind: kind}, t})
				delete(delta, kind)
			}
		}
		calls, _ := delta["tool_calls"].([]any)
		if len(calls) > 0 || delta["function_call"] != nil {
			s.tools[i] = true
		}
		named := false
		for _, y := range calls {
			call, _ := y.(map[string]any)
			fn, _ := call["function"].(map[string]any)
			if t, ok := fn["arguments"].(string); ok {
				texts = append(texts, text{channelKey{index: i, kind: kindArgs, tool: number(call["index"])}, t})
				fn["arguments"] = ""
			}
			named = named || call["id"] != nil || fn["name"] != nil
		}
		for k, val := range delta {
			keep = keep || k != "tool_calls" && val != nil
		}
		keep = keep || named
		if choice["finish_reason"] != nil {
			finished = append(finished, i)
			keep = true
		}
		v, ok := s.walk(delta, "delta")
		if !ok {
			return
		}
		choice["delta"] = v
	}
	// Text of this event goes out after its role or tool name, but before its
	// finish reason.
	if keep && len(finished) == 0 {
		s.frame("", obj)
	}
	for _, t := range texts {
		s.push(t.k, t.s)
	}
	if len(finished) == 0 {
		return
	}
	s.flush(func(k channelKey) bool { return slices.Contains(finished, k.index) })
	if s.terminated {
		return
	}
	for _, i := range finished {
		if s.judge(i); s.terminated {
			return
		}
	}
	if s.settle(); s.terminated {
		return
	}
	for _, i := range finished {
		s.choices[i] = true
	}
	s.frame("", obj)
}

func (s *Stream) messagesEvent(name string, obj map[string]any) {
	typ, _ := obj["type"].(string)
	if name == "" {
		name = typ
	}
	index := number(obj["index"])
	all := func(channelKey) bool { return true }
	here := func(k channelKey) bool { return k.index == index }
	// check replaces one member of the event with its checked form.
	check := func(m map[string]any, key string) bool {
		if m[key] == nil {
			return true
		}
		v, ok := s.walk(m[key], key)
		if ok {
			m[key] = v
		}
		return ok
	}
	var after []func()
	switch typ {
	case "message_start":
		msg, _ := obj["message"].(map[string]any)
		if msg != nil && !check(msg, "content") {
			return
		}
		s.started = true
		if id, ok := msg["id"].(string); ok {
			s.id = id
		}
	case "content_block_start":
		block, _ := obj["content_block"].(map[string]any)
		for _, kind := range []string{kindText, kindThinking} {
			if t, ok := block[kind].(string); ok && t != "" {
				block[kind] = ""
				after = append(after, func() { s.push(channelKey{index: index, kind: kind}, t) })
			}
		}
		if typ, _ := block["type"].(string); strings.HasSuffix(typ, "tool_use") {
			s.tools[0] = true
		}
		if !check(obj, "content_block") {
			return
		}
		s.open = append(s.open, index)
	case "content_block_delta":
		delta, _ := obj["delta"].(map[string]any)
		switch delta["type"] {
		case "text_delta":
			t, _ := delta["text"].(string)
			s.push(channelKey{index: index, kind: kindText}, t)
			return
		case "thinking_delta":
			t, _ := delta["thinking"].(string)
			s.push(channelKey{index: index, kind: kindThinking}, t)
			return
		case "input_json_delta":
			t, _ := delta["partial_json"].(string)
			s.push(channelKey{index: index, kind: kindArgs}, t)
			return
		case "signature_delta":
			s.flush(here)
		default:
			if !check(obj, "delta") {
				return
			}
		}
	case "content_block_stop":
		s.flush(here)
		s.open = slices.DeleteFunc(s.open, func(i int) bool { return i == index })
	case "message_delta":
		s.flush(all)
		if s.judge(0); s.terminated {
			return
		}
		// The stop reason is a setting, not text for a check.
		w := &walker{rules: s.rules}
		if obj["delta"] != nil {
			obj["delta"] = w.value(obj["delta"], "delta", false)
		}
		if !s.took(w) {
			return
		}
		if s.settle(); s.terminated {
			return
		}
	case "message_stop":
		s.flush(all)
		s.judge(0)
		s.settle()
	case "error":
		s.flush(all)
		if !check(obj, "error") {
			return
		}
	case "ping":
	default:
		for k := range obj {
			if k != "type" && k != "index" && !check(obj, k) {
				return
			}
		}
	}
	if s.terminated {
		return
	}
	s.frame(name, obj)
	for _, f := range after {
		f()
	}
}
