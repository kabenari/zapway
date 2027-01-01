package guardrails

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
)

func set(t *testing.T, rules string) *Set {
	t.Helper()
	r, err := Parse(json.RawMessage(rules))
	if err != nil {
		t.Fatal(err)
	}
	return NewSet(r)
}

func chatChunk(content string) string {
	b, _ := json.Marshal(content)
	return `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":` + string(b) + `},"finish_reason":null}]}` + "\n\n"
}

const chatEnd = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"

// text joins the content deltas of a chat stream.
func text(t *testing.T, out string) string {
	t.Helper()
	var b strings.Builder
	for line := range strings.SplitSeq(out, "\n") {
		data, ok := strings.CutPrefix(line, "data: {")
		if !ok {
			continue
		}
		var ch struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte("{"+data), &ch); err != nil {
			t.Fatal(err)
		}
		for _, c := range ch.Choices {
			b.WriteString(c.Delta.Content)
		}
	}
	return b.String()
}

// run feeds the frames to a new chat filter, cut into pieces of size n bytes.
func run(s *Set, stream string, n int) (string, *Stream) {
	f := s.NewStream(canonical.SurfaceChatCompletions, "id", "m", nil)
	var out strings.Builder
	for len(stream) > 0 {
		k := min(n, len(stream))
		out.Write(f.Write([]byte(stream[:k])))
		stream = stream[k:]
	}
	out.Write(f.Close())
	return out.String(), f
}

// The "done when" of WI-37: a match split anywhere is redacted.
func TestStreamRedactsAcrossChunkBoundaries(t *testing.T) {
	s := set(t, `[{"type":"pii","entities":["email"],"action":"redact"}]`)
	for _, tail := range []int{0, 10, 300, 2000} {
		full := strings.Repeat("a ", 200) + "mail jane.doe@example.com now " + strings.Repeat("é ", tail)
		want := strings.Replace(full, "jane.doe@example.com", "[REDACTED_EMAIL]", 1)
		for size := 1; size <= 40; size++ {
			var in strings.Builder
			r := []rune(full)
			for i := 0; i < len(r); i += size {
				in.WriteString(chatChunk(string(r[i:min(i+size, len(r))])))
			}
			out, f := run(s, in.String()+chatEnd, 7+size)
			if got := text(t, out); got != want {
				t.Fatalf("tail %d size %d:\n%q\nwant\n%q", tail, size, got, want)
			}
			if strings.Contains(out, "jane") || !f.Report().Has(Redact) || !strings.HasSuffix(out, "data: [DONE]\n\n") {
				t.Fatalf("tail %d size %d: %s", tail, size, out)
			}
		}
	}
}

func TestStreamKeepsTheWindowUnreleased(t *testing.T) {
	f := set(t, `[{"type":"regex","pattern":"zzz","action":"redact"}]`).NewStream(canonical.SurfaceChatCompletions, "id", "m", nil)
	got := text(t, string(f.Write([]byte(chatChunk(strings.Repeat("x", 300))))))
	if len(got) != 300-window {
		t.Fatalf("released %d characters", len(got))
	}
}

func TestStreamBlockTerminates(t *testing.T) {
	s := set(t, `[{"type":"blocked_words","words":["tundra"],"action":"block"}]`)
	for size := 1; size <= 8; size++ {
		full := "the tundra is cold and wide"
		var in strings.Builder
		for i := 0; i < len(full); i += size {
			in.WriteString(chatChunk(full[i:min(i+size, len(full))]))
		}
		out, f := run(s, in.String()+chatEnd, 1024)
		if !f.Terminated() || strings.Contains(text(t, out), "tundra") || !strings.Contains(out, `"finish_reason":"content_filter"`) {
			t.Fatalf("size %d: %s", size, out)
		}
	}
	// A longer word that starts the same is not the blocked one.
	out, f := run(s, chatChunk("tundra")+chatChunk("like")+chatEnd, 1024)
	if f.Terminated() || text(t, out) != "tundralike" {
		t.Fatalf("whole words only: %s", out)
	}
}

func TestStreamBufferFull(t *testing.T) {
	s := set(t, `[{"type":"regex","pattern":"secret","action":"block","buffer":"full"}]`)
	f := s.NewStream(canonical.SurfaceChatCompletions, "id", "m", nil)
	if out := f.Write([]byte(chatChunk(strings.Repeat("x", 600)) + chatChunk("secret"))); len(out) != 0 {
		t.Fatalf("released early: %s", out)
	}
	out := string(f.Close())
	if !f.Terminated() || strings.Contains(out, "xxx") || !strings.Contains(out, "content_filter") {
		t.Fatalf("out %s", out)
	}
	clean, f := run(s, chatChunk("fine")+chatEnd, 5)
	if f.Terminated() || text(t, clean) != "fine" {
		t.Fatalf("clean %s", clean)
	}
}

func TestStreamToolArguments(t *testing.T) {
	s := set(t, `[{"type":"pii","entities":["email"],"action":"redact"}]`)
	call := func(args string) string {
		b, _ := json.Marshal(args)
		return `data: {"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"t1","type":"function","function":{"name":"send","arguments":` + string(b) + `}}]},"finish_reason":null}]}` + "\n\n"
	}
	// The escape hides the address from a plain text search.
	out, _ := run(s, call(`{"to":"ja\u006ee@exa`)+call(`mple.com","n":1}`)+chatEnd, 11)
	if strings.Contains(out, "example.com") || !strings.Contains(out, "REDACTED_EMAIL") || !strings.Contains(out, `"name":"send"`) {
		t.Fatalf("out %s", out)
	}
}

func TestStreamAuditAndUnreadable(t *testing.T) {
	s := set(t, `[{"type":"regex","pattern":"secret","action":"audit"}]`)
	out, f := run(s, chatChunk("a sec")+chatChunk("ret")+chatEnd, 9)
	if text(t, out) != "a secret" || !f.Report().Has(Audit) {
		t.Fatalf("out %s report %+v", out, f.Report())
	}
	if before := len(f.Report().Hits); len(f.Close()) != 0 || len(f.Report().Hits) != before || f.Report().Hits[0].Count != 1 {
		t.Fatalf("closing again changes nothing: %+v", f.Report())
	}
	out, f = run(s, "data: {not json secret\n\n", 100)
	if !f.Terminated() || !f.Report().Failed || strings.Contains(out, "secret") {
		t.Fatalf("must fail closed: %s", out)
	}
	open := set(t, `[{"type":"regex","pattern":"secret","action":"block","on_error":"allow"}]`)
	out, f = run(open, "data: {not json\n\n", 100)
	if f.Terminated() || !f.Report().Skipped || out != "data: {not json\n\n" {
		t.Fatalf("allow: %q", out)
	}
}

func TestInput(t *testing.T) {
	s := set(t, `[{"type":"pii","action":"redact"},{"type":"blocked_words","words":["tundra"],"action":"block"}]`)
	body := `{"model":"a/m","seed":4111111111111111,"messages":[
		{"role":"user","content":"card 4111 1111 1111 1111, ip 10.1.2.3, ssn 123-45-6789, call +44 20 7946 0958"},
		{"role":"assistant","tool_calls":[{"id":"t","type":"function","function":{"name":"f","arguments":"{\"card\":4111111111111111}"}}]},
		{"role":"user","content":[{"type":"text","text":"a@b.io"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`
	out, rep, err := s.Input(canonical.SurfaceChatCompletions, []byte(body))
	if err != nil || rep.Has(Block) || !rep.Has(Redact) {
		t.Fatal(err, rep)
	}
	for _, leak := range []string{"4111 1111", "10.1.2.3", "123-45-6789", "7946", "a@b.io", `\"card\":4111`} {
		if strings.Contains(string(out), leak) {
			t.Errorf("%q survived: %s", leak, out)
		}
	}
	if !strings.Contains(string(out), `"seed":4111111111111111`) || !strings.Contains(string(out), "base64,AAAA") {
		t.Errorf("parameters and files must be left alone: %s", out)
	}
	// Tool results, tool inputs and tool definitions are checked too.
	for _, b := range []string{
		`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"x","content":[{"type":"text","text":"Tundra"}]}]}]}`,
		`{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"x","name":"f","input":{"type":"tundra"}}]}]}`,
		`{"tools":[{"name":"f","description":"about the tundra"}]}`,
		`{"messages":[],"messages_extra":"tundra"}`,
		// Signed thinking cannot be rewritten.
		`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"mail a@b.io","signature":"s"}]}]}`,
	} {
		if _, rep, err := s.Input(canonical.SurfaceMessages, []byte(b)); err != nil || !rep.Has(Block) {
			t.Errorf("not blocked: %s", b)
		}
	}
	if _, _, err := s.Input(canonical.SurfaceEmbeddings, []byte(`{"input":[1,2,3]}`)); !errors.Is(err, ErrUnreadable) {
		t.Error("token input must fail closed", err)
	}
	if _, _, err := s.Input(canonical.SurfaceChatCompletions, []byte(`{"a":1} x`)); !errors.Is(err, ErrNotJSON) {
		t.Error("trailing data", err)
	}
}

func TestOutputUnreadableFailsClosed(t *testing.T) {
	s := set(t, `[{"type":"regex","pattern":"secret","action":"redact"}]`)
	for _, body := range []string{`not json`, `{"choices":"secret"}`} {
		if out, _, err := s.Output(canonical.SurfaceChatCompletions, []byte(body)); !errors.Is(err, ErrUnreadable) || out != nil {
			t.Errorf("%s: %s %v", body, out, err)
		}
	}
	open := set(t, `[{"type":"regex","pattern":"secret","action":"redact","on_error":"allow"}]`)
	if _, rep, err := open.Output(canonical.SurfaceChatCompletions, []byte(`not json`)); err != nil || !rep.Skipped {
		t.Error("allow", err)
	}
}

func TestMaxTokens(t *testing.T) {
	s := set(t, `[{"type":"max_tokens","limit":5,"action":"block"}]`)
	_, rep, err := s.Input(canonical.SurfaceChatCompletions, []byte(`{"messages":[{"role":"user","content":"`+strings.Repeat("a", 40)+`"}]}`))
	if err != nil || !rep.Has(Block) {
		t.Fatal(err, rep)
	}
	if _, f := run(s, chatChunk(strings.Repeat("a", 40))+chatEnd, 99); !f.Terminated() {
		t.Fatal("output over the limit")
	}
}

func TestParseRefusesWhatCannotRun(t *testing.T) {
	for _, bad := range []string{
		`{}`, `[{"type":"llama_guard","action":"block"}]`, `[{"type":"regex","action":"block"}]`,
		`[{"type":"regex","pattern":"(","action":"block"}]`, `[{"type":"regex","pattern":"a*","action":"block"}]`,
		`[{"type":"pii","action":"mask"}]`, `[{"type":"pii","action":"redact","entity":["email"]}]`,
		`[{"type":"pii","action":"redact","entities":["passport"]}]`, `[{"type":"max_tokens","limit":1,"action":"redact"}]`,
		`[{"type":"blocked_words","words":[""],"action":"block"}]`, `[{"type":"pii","action":"block","words":["a"]}]`,
	} {
		if _, err := Parse(json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if r, err := Parse(json.RawMessage(`null`)); err != nil || NewSet(r) != nil {
		t.Error("null is no rules")
	}
}

// Responses events: text is held back across deltas, arguments are checked
// whole, and an event no rule can read ends the stream.
func TestResponsesStream(t *testing.T) {
	rules, err := Parse(json.RawMessage(`[{"type":"pii","entities":["email"],"action":"redact"}]`))
	if err != nil {
		t.Fatal(err)
	}
	ev := func(typ, rest string) string {
		return "event: " + typ + "\ndata: {\"type\":\"" + typ + "\"," + rest + "}\n\n"
	}
	in := ev("response.created", `"response":{"id":"resp_1","output":[]}`) +
		ev("response.function_call_arguments.delta", `"output_index":1,"item_id":"fc","delta":"{\"to\":\"bob@"`) +
		ev("response.function_call_arguments.delta", `"output_index":1,"item_id":"fc","delta":"example.com\"}"`) +
		ev("response.function_call_arguments.done", `"output_index":1,"item_id":"fc","arguments":"{\"to\":\"bob@example.com\"}"`) +
		ev("response.reasoning_summary_text.delta", `"output_index":0,"summary_index":0,"delta":"ann@","obfuscation":"x"`) +
		ev("response.reasoning_summary_text.delta", `"output_index":0,"summary_index":0,"delta":"example.com"`) +
		ev("response.output_item.done", `"output_index":0,"item":{"type":"reasoning","summary":[{"type":"summary_text","text":"ann@example.com"}]}`) +
		ev("response.completed", `"response":{"id":"resp_1","output":[]}`)
	s := NewSet(rules).NewStream(canonical.SurfaceResponses, "id", "m", nil)
	var out []byte
	for i := 0; i < len(in); i += 7 {
		out = append(out, s.Write([]byte(in[i:min(i+7, len(in))]))...)
	}
	out = append(out, s.Close()...)
	got := string(out)
	if strings.Contains(got, "example.com") || strings.Contains(got, "obfuscation") || !strings.Contains(got, "response.completed") ||
		!strings.Contains(got, "function_call_arguments.delta") || s.Terminated() {
		t.Fatal(got)
	}

	s = NewSet(rules).NewStream(canonical.SurfaceResponses, "id", "m", nil)
	got = string(s.Write([]byte(ev("response.audio.delta", `"delta":"AAAA"`))))
	if !s.Terminated() || strings.Contains(got, "AAAA") || !strings.Contains(got, "response.incomplete") {
		t.Fatal(got)
	}
}
