package dataplane

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// fakeResponses is an OpenAI /v1/responses upstream. Every reply has its own id.
type fakeResponses struct {
	name   string
	n      atomic.Int32
	status atomic.Int32 // non-zero: fail with it
	text   string
	total  int
}

func (f *fakeResponses) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s := f.status.Load(); s != 0 {
		w.WriteHeader(int(s))
		return
	}
	id := fmt.Sprintf("resp_%s_%d", f.name, f.n.Add(1))
	text := f.text
	if text == "" {
		text = "hi"
	}
	total := max(f.total, 18)
	reply := fmt.Sprintf(`{"id":%q,"object":"response","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":%q,"annotations":[]}]}],"usage":{"input_tokens":11,"output_tokens":%d,"total_tokens":%d}}`,
		id, text, total-11, total)
	if r.Header.Get("Accept") != "text/event-stream" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(typ, rest string) {
		_, _ = fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q,\"sequence_number\":0,%s}\n\n", typ, typ, rest)
	}
	event("response.created", fmt.Sprintf(`"response":{"id":%q,"status":"in_progress","output":[]}`, id))
	const at = `"item_id":"msg_1","output_index":0,"content_index":0,`
	for i := 0; i < len(text); i += 3 {
		event("response.output_text.delta", at+fmt.Sprintf(`"delta":%q`, text[i:min(i+3, len(text))]))
	}
	event("response.output_text.done", at+fmt.Sprintf(`"text":%q`, text))
	event("response.completed", `"response":`+reply)
}

type respEnv struct {
	*env
	a, b   *fakeResponses
	ua, ub *upstreamRecorder
	srv    *httptest.Server
}

// responsesEnv is the alias "pair": round-robin over two OpenAI targets, "a"
// with two credentials.
func responsesEnv(t *testing.T) *respEnv {
	t.Helper()
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	r := &respEnv{env: e, a: &fakeResponses{name: "a"}, b: &fakeResponses{name: "b"}}
	r.ua = addNative(e, "a", "openai", r.a.ServeHTTP)
	e.addCredential("a", "second", "sk-second", 1)
	r.ub = addNative(e, "b", "openai", r.b.ServeHTTP)
	e.setAlias("pair", e.setConfig("pair", `{"strategy":{"mode":"roundrobin"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`))
	r.srv = e.server()
	return r
}

// post sends body with token and returns the status, the reply and its headers.
func (r *respEnv) post(t *testing.T, token, body string) (int, string, http.Header) {
	t.Helper()
	res := r.doPathCtx(t.Context(), r.srv, token, http.MethodPost, "/v1/responses", body)
	got := readAll(t, res.Body)
	return res.StatusCode, got, res.Header
}

// ok is post with the valid key, expecting 200; it returns the response id.
func (r *respEnv) ok(t *testing.T, body string) string {
	t.Helper()
	code, got, _ := r.post(t, r.token, body)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s\n%s", code, got, r.logs.String())
	}
	_, rest, found := strings.Cut(got, `"id":"resp_`)
	if !found {
		t.Fatalf("no response id: %s", got)
	}
	id, _, _ := strings.Cut(rest, `"`)
	return "resp_" + id
}

func follow(id string, extra string) string {
	return `{"model":"pair","previous_response_id":"` + id + `","input":"more"` + extra + `}`
}

func (r *respEnv) calls() int32 { return r.ua.calls.Load() + r.ub.calls.Load() }

// The WI-33 "done when".
func TestResponsesFollowUpsPinToTheirTarget(t *testing.T) {
	for _, stream := range []string{"", `,"stream":true`} {
		t.Run("stream"+stream, func(t *testing.T) {
			r := responsesEnv(t)
			for range 4 { // a and b, with each of a's credentials
				up := r.ua
				id := r.ok(t, `{"model":"pair","input":"go"`+stream+`}`)
				if strings.HasPrefix(id, "resp_b") {
					up = r.ub
				}
				auth := up.lastAuth()
				for range 3 {
					before := up.calls.Load()
					next := r.ok(t, follow(id, stream))
					if up.calls.Load() != before+1 || up.lastAuth() != auth {
						t.Fatalf("%s left its target or credential (auth %q, was %q)", id, up.lastAuth(), auth)
					}
					if !strings.Contains(up.lastBody(), `"previous_response_id":"`+id+`"`) {
						t.Fatalf("id not forwarded: %s", up.lastBody())
					}
					id = next // chains keep pinning
				}
			}
		})
	}
}

func TestResponsesOtherKeysCannotContinue(t *testing.T) {
	r := responsesEnv(t)
	id := r.ok(t, `{"model":"pair","input":"go"}`)

	// Same org, user and team: still another key.
	gk, err := secrets.GenerateKey()
	must(t, err)
	vk, err := r.st.CreateVirtualKey(t.Context(), store.VirtualKey{OrgID: r.orgID, Name: "peer", KeyHash: gk.Hash,
		KeyPrefix: gk.Prefix, UserID: &r.userID, TeamID: &r.teamID})
	must(t, err)
	r.setPolicy(store.ScopeKey, vk.ID, completeLimits)

	before := r.calls()
	code, theirs, _ := r.post(t, gk.Plaintext.Reveal(), follow(id, ""))
	if code != http.StatusBadRequest || !strings.Contains(theirs, "previous_response_not_found") {
		t.Fatalf("peer: %d %s", code, theirs)
	}
	code, unknown, _ := r.post(t, r.token, follow("resp_never", ""))
	if code != http.StatusBadRequest || unknown != theirs {
		t.Fatalf("an unknown id differs from another key's: %d %s", code, unknown)
	}
	if r.calls() != before {
		t.Fatal("upstream was called")
	}
}

func TestResponsesNoFallbackWhenPinnedTargetIsGone(t *testing.T) {
	r := responsesEnv(t)
	id := r.ok(t, `{"model":"pair","input":"go"}`)
	pinned, other := r.a, r.ub
	if strings.HasPrefix(id, "resp_b") {
		pinned, other = r.b, r.ua
	}
	before := other.calls.Load()
	pinned.status.Store(http.StatusInternalServerError)
	code, got, _ := r.post(t, r.token, follow(id, ""))
	if code != http.StatusServiceUnavailable || !strings.Contains(got, "affinity_target_unavailable") {
		t.Fatalf("down: %d %s", code, got)
	}
	// The model the client names no longer includes the target.
	slug := "a/m"
	if pinned == r.a {
		slug = "b/m"
	}
	code, got, _ = r.post(t, r.token, strings.Replace(follow(id, ""), `"pair"`, `"`+slug+`"`, 1))
	if code != http.StatusServiceUnavailable || !strings.Contains(got, "affinity_target_unavailable") {
		t.Fatalf("other model: %d %s", code, got)
	}
	if other.calls.Load() != before {
		t.Fatal("fell back")
	}
	// Deny rules still apply to the pinned target.
	r.setPolicy(store.ScopeKey, r.keyID, `{"deny":["a/*","b/*"]}`)
	if code, got, _ = r.post(t, r.token, follow(id, "")); code != http.StatusForbidden {
		t.Fatalf("denied: %d %s", code, got)
	}
}

func TestResponsesRefusesOtherReferences(t *testing.T) {
	r := responsesEnv(t)
	for name, body := range map[string]string{
		"conversation":       `"conversation":"conv_1","input":"x"`,
		"prompt template":    `"prompt":{"id":"pmpt_1"}`,
		"item reference":     `"input":[{"type":"item_reference","id":"msg_1"}]`,
		"bare id":            `"input":[{"id":"msg_1"}]`,
		"reasoning by id":    `"input":[{"type":"reasoning","id":"rs_1","summary":[]}]`,
		"image call by id":   `"input":[{"type":"image_generation_call","id":"ig_1"}]`,
		"file id":            `"input":[{"role":"user","content":[{"type":"input_file","file_id":"file_1"}]}]`,
		"unknown item":       `"input":[{"type":"something_new","id":"x"}]`,
		"duplicate key":      `"input":[{"type":"item_reference","type":"message","role":"user","content":"x"}]`,
		"hosted tool":        `"input":"x","tools":[{"type":"web_search_preview_2025_03_11"}]`,
		"hosted shell":       `"input":"x","tools":[{"type":"shell","environment":{"type":"container_auto"}}]`,
		"nested hosted tool": `"input":"x","tools":[{"type":"namespace","name":"n","tools":[{"type":"mcp"}]}]`,
		"background":         `"input":"x","background":true`,
		"loaded hosted tool": `"input":[{"type":"tool_search_output","call_id":"c","tools":[{"type":"web_search"}]}]`,
		"previous not text":  `"input":"x","previous_response_id":["resp_1"]`,
	} {
		code, got, _ := r.post(t, r.token, `{"model":"pair",`+body+`}`)
		if code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, code, got)
		}
	}
	if r.calls() != 0 {
		t.Fatal("upstream was called")
	}

	r.ok(t, `{"model":"pair","tools":[{"type":"function","name":"f"},{"type":"shell","environment":{"type":"local"}}],
		"input":[{"role":"user","content":"x"},{"type":"function_call","call_id":"c","name":"f","arguments":""},
		{"type":"function_call_output","call_id":"c","output":"ok"},{"type":"reasoning","encrypted_content":"abc","summary":[]}]}`)
	r.keyPolicy(`{"extra_fields":["tool:web_search_preview","tool:mcp","prompt","file_id"]}`)
	r.ok(t, `{"model":"pair","prompt":{"id":"pmpt_1"},"tools":[{"type":"web_search_preview_2025_03_11"},{"type":"mcp"}],
		"input":[{"type":"web_search_call","id":"ws","action":{"type":"search"}},{"role":"user","content":[{"type":"input_file","file_id":"file_1"}]}]}`)
}

func TestResponsesStoreAndZeroRetention(t *testing.T) {
	r := responsesEnv(t)
	id := r.ok(t, `{"model":"pair","store":false,"input":"go"}`)
	if code, got, _ := r.post(t, r.token, follow(id, "")); code != http.StatusBadRequest {
		t.Fatalf("an unstored response was continued: %d %s", code, got)
	}
	r.keyPolicy(`{"zero_retention":true,"extra_fields":["store"]}`)
	id = r.ok(t, `{"model":"pair","store":true,"input":"go"}`)
	sent := r.ua.lastBody() + r.ub.lastBody()
	if strings.Contains(sent, `"store":true`) || !strings.Contains(sent, `"store":false`) {
		t.Fatalf("sent %s", sent)
	}
	if code, got, _ := r.post(t, r.token, follow(id, "")); code != http.StatusBadRequest {
		t.Fatalf("a zero-retention response was recorded: %d %s", code, got)
	}
}

// The history the provider bills counts against the budget.
func TestResponsesFollowUpReservesHistory(t *testing.T) {
	r := responsesEnv(t)
	r.a.total, r.b.total = 600, 600
	id := r.ok(t, `{"model":"pair","input":"go"}`)
	r.setPolicy(store.ScopeKey, r.keyID, `{"budget_enforcement":"strict"}`)
	r.setBudget(store.ScopeKey, r.keyID, store.PeriodDaily, 1_600_000, 0) // about 1600 tokens
	limit := func(body string) int {
		t.Helper()
		r.ok(t, body)
		up := r.ua
		if strings.HasPrefix(id, "resp_b") {
			up = r.ub
		}
		var sent struct {
			Max int `json:"max_output_tokens"`
		}
		must(t, json.Unmarshal([]byte(up.lastBody()), &sent))
		return sent.Max
	}
	got := limit(follow(id, `,"max_output_tokens":100000`))
	// 1600 tokens fit; 600 of them are the history.
	if got <= 0 || got > 1000 {
		t.Fatalf("max_output_tokens %d does not leave room for 600 tokens of history", got)
	}
}

func TestResponsesTranslatedTarget(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	var stream atomic.Bool
	up := e.addUpstream("compat", func(w http.ResponseWriter, _ *http.Request) {
		if stream.Load() {
			sseFrames(w, roleChunk, chunkJSON("mail bob@"), chunkJSON("example.com now"), finishChunk, usageChunk, "[DONE]")
			return
		}
		okChat(w, nil)
	})
	srv := e.server()
	post := func(body string) (int, string, http.Header) {
		r := e.doPath(srv, http.MethodPost, "/v1/responses", body)
		got := readAll(t, r.Body)
		return r.StatusCode, got, r.Header
	}
	code, got, hdr := post(`{"model":"compat/m","instructions":"be brief","input":[{"role":"developer","content":"dev"},{"role":"user","content":[{"type":"input_text","text":"go"}]},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"ok"}],"tools":[{"type":"function","name":"f","parameters":{"type":"object"}}]}`)
	if code != http.StatusOK || !strings.Contains(got, `"object":"response"`) || !strings.Contains(got, `"output_text"`) ||
		hdr.Get(headerWarning) != warnStoreIgnored {
		t.Fatalf("%d %q %s", code, hdr.Get(headerWarning), got)
	}
	for _, want := range []string{`"be brief"`, `"tool_calls"`, `"tool_call_id":"c"`, `"function"`} {
		if !strings.Contains(up.lastBody(), want) {
			t.Fatalf("upstream body lacks %s: %s", want, up.lastBody())
		}
	}
	var reply struct{ ID string }
	must(t, json.Unmarshal([]byte(got), &reply))
	if code, got, _ = post(`{"model":"compat/m","previous_response_id":"` + reply.ID + `","input":"more"}`); code != http.StatusBadRequest {
		t.Fatalf("translated follow-up: %d %s", code, got)
	}

	stream.Store(true)
	e.keyPolicy(`{"guardrails":[{"type":"pii","entities":["email"],"action":"redact"}]}`)
	code, got, _ = post(`{"model":"compat/m","stream":true,"store":false,"input":"go"}`)
	if code != http.StatusOK || strings.Contains(got, "example.com") || !strings.Contains(got, "event: response.completed") ||
		!strings.Contains(got, "event: response.output_text.delta") {
		t.Fatalf("%d %s", code, got)
	}
}

func TestResponsesGuardrails(t *testing.T) {
	const secret = "mail bob@example.com now"
	for _, stream := range []string{"", `,"stream":true`} {
		t.Run("redact"+stream, func(t *testing.T) {
			r := responsesEnv(t)
			r.a.text, r.b.text = secret, secret
			r.keyPolicy(`{"guardrails":[{"type":"pii","entities":["email"],"action":"redact"}]}`)
			code, got, _ := r.post(t, r.token, `{"model":"pair","input":"`+secret+`"`+stream+`}`)
			if code != http.StatusOK || strings.Contains(got, "bob@") || strings.Contains(got, "example.com") || !strings.Contains(got, "now") {
				t.Fatalf("%d %s", code, got)
			}
			if sent := r.ua.lastBody() + r.ub.lastBody(); strings.Contains(sent, "example.com") {
				t.Fatalf("input not redacted: %s", sent)
			}
		})
		t.Run("block"+stream, func(t *testing.T) {
			r := responsesEnv(t)
			r.a.text, r.b.text = "tundra", "tundra"
			r.keyPolicy(`{"guardrails":[{"type":"blocked_words","words":["tundra"],"action":"block","on":"output"}]}`)
			code, got, _ := r.post(t, r.token, `{"model":"pair","input":"go"`+stream+`}`)
			if code != http.StatusOK || strings.Contains(got, "tundra") || !strings.Contains(got, "content_filter") {
				t.Fatalf("%d %s", code, got)
			}
			// A stopped reply cannot be continued.
			_, rest, _ := strings.Cut(got, `"id":"resp_`)
			id, _, _ := strings.Cut(rest, `"`)
			if code, got, _ = r.post(t, r.token, follow("resp_"+id, "")); code != http.StatusBadRequest {
				t.Fatalf("follow-up: %d %s", code, got)
			}
			if ev := r.events.next(t); ev.Tags[TagGuardrail] == "" || ev.Outcome != telemetry.OutcomeOK {
				t.Fatalf("event %+v", ev)
			}
		})
	}
}
