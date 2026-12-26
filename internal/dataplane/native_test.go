package dataplane

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/affinity"
	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
	_ "github.com/zapway/zapway/providers/anthropic" // native /v1/messages
	_ "github.com/zapway/zapway/providers/openai"    // native /v1/responses
)

// fakeTranslator stands in for the WI-32/33 translators.
type fakeTranslator struct{}

func (fakeTranslator) Request(body []byte) (*canonical.ChatRequest, error) {
	var in struct {
		Model     string `json:"model"`
		MaxTokens *int   `json:"max_tokens"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	return &canonical.ChatRequest{Model: in.Model, MaxTokens: in.MaxTokens,
		Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent("translated")}}}, nil
}

func (fakeTranslator) Response(model, _ string, resp *canonical.ChatResponse, _ canonical.Usage) ([]byte, error) {
	return json.Marshal(map[string]string{"translated_for": model, "text": resp.Choices[0].Message.Content.Text()})
}

func (fakeTranslator) Stream(string, string) surfaceStream { return fakeStream{} }

type fakeStream struct{}

func (fakeStream) Event(ev canonical.Event) ([]byte, error) {
	if ev.Delta.Text == "" {
		return nil, nil
	}
	return []byte("data: " + ev.Delta.Text + "\n\n"), nil
}
func (fakeStream) End(canonical.Usage) ([]byte, error) { return []byte("data: end\n\n"), nil }

// surfaceServer registers both native ingresses the way WI-32 and WI-33 will.
func surfaceServer(e *env, tr surfaceTranslator) *httptest.Server {
	g := New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Admitter: e.adm, Affinity: e.aff})
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/messages", g.chat.serveSurface(surfaceIngress{surface: canonical.SurfaceMessages, translator: tr}))
	mux.HandleFunc("/v1/responses", g.chat.serveSurface(surfaceIngress{surface: canonical.SurfaceResponses, translator: tr}))
	srv := httptest.NewServer(chain(mux, g.chat.log, g.chat.now, 1<<20, time.Minute))
	e.t.Cleanup(srv.Close)
	return srv
}

// addNative adds provider slug of type typ with one model "m" and a credential.
func addNative(e *env, slug, typ string, h http.HandlerFunc) *upstreamRecorder {
	e.t.Helper()
	ctx := e.t.Context()
	rec := &upstreamRecorder{handler: h}
	srv := httptest.NewServer(rec)
	e.t.Cleanup(srv.Close)
	p, err := e.st.CreateProvider(ctx, store.Provider{OrgID: e.orgID, Slug: slug, Type: typ, Name: slug, BaseURL: srv.URL, Enabled: true})
	must(e.t, err)
	_, err = e.st.CreateModel(ctx, store.Model{ProviderID: p.ID, Name: "m", UpstreamID: "up-native", Enabled: true,
		PricingOverride: json.RawMessage(`{"input_per_mtok":1,"output_per_mtok":1}`)})
	must(e.t, err)
	e.rebuild()
	e.addCredential(slug, "k", providerSecret, 1)
	return rec
}

// nativeEnv is a config that tries a translated target first, then a native one.
func nativeEnv(t *testing.T, typ, reply string) (e *env, translated, native *upstreamRecorder) {
	t.Helper()
	e = newEnv(t, http.HandlerFunc(okChat), envOpts{})
	translated = e.addUpstream("compat", okChat)
	native = addNative(e, "nat", typ, func(w http.ResponseWriter, _ *http.Request) {
		ct := "application/json"
		if strings.HasPrefix(reply, "event:") {
			ct = "text/event-stream"
		}
		w.Header().Set("Content-Type", ct)
		_, _ = io.WriteString(w, reply)
	})
	e.setAlias("mixed", e.setConfig("mixed", `{"strategy":{"mode":"fallback"},"targets":[{"model":"compat/m"},{"model":"nat/m"}]}`))
	return e, translated, native
}

const (
	messageReply  = `{"id":"msg_up","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":11,"output_tokens":7}}`
	responseReply = `{"id":"resp_up","object":"response","output":[],"usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18}}`
	signedBody    = `{"model":"mixed","max_tokens":64,"future_field":{"a":"<b>"},"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"SIG=="}]},{"role":"user","content":"go"}]}`
)

// The WI-31 "done when": unsafe requests skip translated targets.
func TestSurfaceUnsafeSkipsTranslatedTargets(t *testing.T) {
	for _, tc := range []struct{ name, typ, path, body, reply string }{
		{"messages signed thinking", "anthropic", "/v1/messages", signedBody, messageReply},
		{"messages server tool", "anthropic", "/v1/messages", `{"model":"mixed","max_tokens":64,"tools":[{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"go"}]}`, messageReply},
		{"responses previous id", "openai", "/v1/responses", `{"model":"mixed","previous_response_id":"resp_1","input":"go"}`, responseReply},
		{"responses encrypted reasoning", "openai", "/v1/responses", `{"model":"mixed","input":[{"type":"reasoning","encrypted_content":"abc"}]}`, responseReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, translated, native := nativeEnv(t, tc.typ, tc.reply)
			e.keyPolicy(`{"extra_fields":["tool:web_search"]}`)
			// A response this key holds on the native target.
			_, nat := provFor(t, e, "nat")
			e.aff = affinity.New(affinity.Options{})
			e.aff.Put(store.ResponseAffinity{ResponseRef: store.ResponseRef{KeyID: e.keyID, ResponseID: "resp_1"},
				OrgID: e.orgID, ProviderID: nat.ID, Slug: "nat/m"})
			r := e.doPath(surfaceServer(e, fakeTranslator{}), http.MethodPost, tc.path, tc.body)
			got := readAll(t, r.Body)
			if r.StatusCode != http.StatusOK || got != tc.reply || r.Header.Get(headerProvider) != "nat" {
				t.Fatalf("status %d provider %q body %s", r.StatusCode, r.Header.Get(headerProvider), got)
			}
			if translated.calls.Load() != 0 || native.calls.Load() != 1 {
				t.Fatalf("translated %d native %d calls", translated.calls.Load(), native.calls.Load())
			}
			if !strings.Contains(native.lastBody(), `"model":"up-native"`) {
				t.Fatalf("model not rewritten: %s", native.lastBody())
			}
			ev := e.events.next(t)
			if ev.Outcome != telemetry.OutcomeOK || ev.Usage.PromptTokens != 11 || ev.Usage.CompletionTokens != 7 ||
				ev.UsageSource != telemetry.UsageProvider || !ev.Priced || ev.CostNanoUSD == 0 || ev.KeyID != e.keyID {
				t.Fatalf("event %+v", ev)
			}

			// Only translated targets: 400, and nothing is called.
			r = e.doPath(surfaceServer(e, fakeTranslator{}), http.MethodPost, tc.path, strings.Replace(tc.body, `"mixed"`, `"compat/m"`, 1))
			if got := readAll(t, r.Body); r.StatusCode != http.StatusBadRequest || !strings.Contains(got, "without translation") {
				t.Fatalf("translated only: %d %s", r.StatusCode, got)
			}
			if translated.calls.Load() != 0 {
				t.Fatal("translated target was called")
			}
		})
	}
}

func TestSurfaceSafeRequestIsTranslated(t *testing.T) {
	e, translated, native := nativeEnv(t, "anthropic", messageReply)
	r := e.doPath(surfaceServer(e, fakeTranslator{}), http.MethodPost, "/v1/messages",
		`{"model":"mixed","max_tokens":64,"messages":[{"role":"user","content":"go"}]}`)
	got := readAll(t, r.Body)
	if r.StatusCode != http.StatusOK || !strings.Contains(got, `"translated_for":"mixed"`) {
		t.Fatalf("%d %s", r.StatusCode, got)
	}
	if translated.calls.Load() != 1 || native.calls.Load() != 0 || !strings.Contains(translated.lastBody(), "translated") {
		t.Fatalf("translated %d native %d body %s", translated.calls.Load(), native.calls.Load(), translated.lastBody())
	}
	if ev := e.events.next(t); ev.Usage.TotalTokens != 18 || ev.Surface != canonical.SurfaceMessages {
		t.Fatalf("event %+v", ev)
	}
}

// Without a translator (until WI-32) translated targets are never used.
func TestSurfaceNoTranslatorUsesNativeOnly(t *testing.T) {
	e, translated, _ := nativeEnv(t, "anthropic", messageReply)
	r := e.doPath(surfaceServer(e, nil), http.MethodPost, "/v1/messages",
		`{"model":"mixed","max_tokens":64,"messages":[{"role":"user","content":"go"}]}`)
	_ = readAll(t, r.Body)
	if r.StatusCode != http.StatusOK || translated.calls.Load() != 0 {
		t.Fatalf("status %d, translated %d", r.StatusCode, translated.calls.Load())
	}
}

func TestSurfaceNativeForwardsBodyAndHidesClientKey(t *testing.T) {
	var hdr http.Header
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	native := addNative(e, "nat", "anthropic", func(w http.ResponseWriter, r *http.Request) {
		hdr = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, messageReply)
	})
	e.keyPolicy(`{"extra_fields":["future_field","beta:some-beta"]}`)
	r := e.doPath(surfaceServer(e, nil), http.MethodPost, "/v1/messages",
		strings.Replace(signedBody, `"mixed"`, `"nat/m"`, 1), "anthropic-beta", "some-beta", "x-gw-metadata", `{"a":"b"}`)
	_ = readAll(t, r.Body)
	var sent map[string]json.RawMessage
	must(t, json.Unmarshal([]byte(native.lastBody()), &sent))
	if string(sent["future_field"]) != `{"a":"<b>"}` || !strings.Contains(string(sent["messages"]), "SIG==") {
		t.Fatalf("body changed: %s", native.lastBody())
	}
	if hdr.Get("X-Api-Key") != providerSecret || hdr.Get("Authorization") != "" ||
		hdr.Get("Anthropic-Beta") != "some-beta" || hdr.Get(headerMetadata) != "" {
		t.Fatalf("upstream headers %v", hdr)
	}
}

func TestSurfaceStreamPassthrough(t *testing.T) {
	const start = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":11,\"output_tokens\":1}}}\n\n"
	const delta = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"0123456789012345678901234567890123456789\"}}\n\n"
	const end = "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":7}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	body := `{"model":"nat/m","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"go"}]}`
	for _, tc := range []struct {
		name, reply string
		outcome     telemetry.Outcome
		output      int
		source      telemetry.UsageSource
	}{
		{"complete", start + delta + end, telemetry.OutcomeOK, 7, telemetry.UsageProvider},
		// A cut stream is charged for the text it relayed, not the opening count.
		{"truncated", start + delta, telemetry.OutcomeStreamError, 12, telemetry.UsageEstimated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
			addNative(e, "nat", "anthropic", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.reply)
			})
			r := e.doPath(surfaceServer(e, nil), http.MethodPost, "/v1/messages", body)
			got := readAll(t, r.Body)
			if !strings.HasPrefix(got, tc.reply) || (tc.outcome == telemetry.OutcomeOK) != (got == tc.reply) {
				t.Fatalf("relayed %q", got)
			}
			if tc.outcome != telemetry.OutcomeOK && !strings.Contains(got, "event: error\ndata: {\"type\":\"error\"") {
				t.Fatalf("no error event: %q", got)
			}
			ev := e.events.next(t)
			if ev.Outcome != tc.outcome || ev.Usage.PromptTokens != 11 || ev.Usage.CompletionTokens != tc.output || ev.UsageSource != tc.source {
				t.Fatalf("event %+v", ev)
			}
		})
	}
}

func TestSurfaceResponsesStreamUsage(t *testing.T) {
	const reply = "event: response.created\ndata: {\"type\":\"response.created\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":11,\"output_tokens\":7}}}\n\n"
	e, _, _ := nativeEnv(t, "openai", reply)
	r := e.doPath(surfaceServer(e, nil), http.MethodPost, "/v1/responses", `{"model":"nat/m","stream":true,"input":"go"}`)
	if got := readAll(t, r.Body); got != reply {
		t.Fatalf("relayed %q", got)
	}
	if ev := e.events.next(t); ev.Outcome != telemetry.OutcomeOK || ev.Usage.TotalTokens != 18 {
		t.Fatalf("event %+v", ev)
	}
}

func TestSurfaceTranslatedStream(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	e.addUpstream("compat", func(w http.ResponseWriter, _ *http.Request) {
		sseFrames(w, roleChunk, chunkJSON("hello"), finishChunk, usageChunk, "[DONE]")
	})
	r := e.doPath(surfaceServer(e, fakeTranslator{}), http.MethodPost, "/v1/messages",
		`{"model":"compat/m","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"go"}]}`)
	if got := readAll(t, r.Body); got != "data: hello\n\ndata: end\n\n" {
		t.Fatalf("relayed %q", got)
	}
	if ev := e.events.next(t); ev.Outcome != telemetry.OutcomeOK || ev.Usage.TotalTokens != 18 {
		t.Fatalf("event %+v", ev)
	}
}

// Passthrough goes through the same gates as chat.
func TestSurfaceNativeEnforcesPolicy(t *testing.T) {
	body := `{"model":"nat/m","max_tokens":100000,"messages":[{"role":"user","content":"go"}]}`
	setup := func(t *testing.T) (*env, *upstreamRecorder, *httptest.Server) {
		e, _, native := nativeEnv(t, "anthropic", messageReply)
		return e, native, surfaceServer(e, nil)
	}
	status := func(t *testing.T, e *env, srv *httptest.Server, token string) (int, string) {
		r := e.doPathCtx(t.Context(), srv, token, http.MethodPost, "/v1/messages", body)
		return r.StatusCode, readAll(t, r.Body)
	}

	t.Run("auth", func(t *testing.T) {
		e, native, srv := setup(t)
		if code, _ := status(t, e, srv, "nope"); code != http.StatusUnauthorized || native.calls.Load() != 0 {
			t.Fatalf("status %d", code)
		}
	})
	t.Run("deny", func(t *testing.T) {
		e, native, srv := setup(t)
		e.setPolicy(store.ScopeKey, e.keyID, `{"deny":["nat/*"]}`)
		code, got := status(t, e, srv, e.token)
		if code != http.StatusForbidden || !strings.Contains(got, `"type":"error"`) || native.calls.Load() != 0 {
			t.Fatalf("%d %s", code, got)
		}
	})
	t.Run("rpm", func(t *testing.T) {
		e, native, srv := setup(t)
		e.setPolicy(store.ScopeKey, e.keyID, `{"rate_limits":{"rpm":1}}`)
		first, _ := status(t, e, srv, e.token)
		second, _ := status(t, e, srv, e.token)
		if first != http.StatusOK || second != http.StatusTooManyRequests || native.calls.Load() != 1 {
			t.Fatalf("%d then %d", first, second)
		}
	})
	t.Run("budget", func(t *testing.T) {
		e, native, srv := setup(t)
		e.setBudget(store.ScopeKey, e.keyID, store.PeriodDaily, 1000, 1000)
		code, _ := status(t, e, srv, e.token)
		if code != http.StatusTooManyRequests || native.calls.Load() != 0 {
			t.Fatalf("status %d", code)
		}
	})
	t.Run("strict clamp", func(t *testing.T) {
		e, native, srv := setup(t)
		e.setPolicy(store.ScopeKey, e.keyID, `{"budget_enforcement":"strict"}`)
		e.setBudget(store.ScopeKey, e.keyID, store.PeriodDaily, 1_000_000, 0) // about 1000 output tokens
		code, got := status(t, e, srv, e.token)
		var sent struct {
			MaxTokens int `json:"max_tokens"`
		}
		must(t, json.Unmarshal([]byte(native.lastBody()), &sent))
		if code != http.StatusOK || sent.MaxTokens <= 0 || sent.MaxTokens > 1000 {
			t.Fatalf("%d max_tokens %d %s", code, sent.MaxTokens, got)
		}
	})
}

func TestSurfaceRejectsBadRequests(t *testing.T) {
	e, _, native := nativeEnv(t, "openai", responseReply)
	srv := surfaceServer(e, nil)
	for _, body := range []string{
		`[]`, `{"input":"x"}`, `{"model":"nat/m","background":true}`,
		`{"model":"nat/m","tools":{}}`, `{"model":"nat/m","input":7}`,
	} {
		r := e.doPath(srv, http.MethodPost, "/v1/responses", body)
		if got := readAll(t, r.Body); r.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, r.StatusCode, got)
		}
	}
	if native.calls.Load() != 0 {
		t.Fatal("upstream was called")
	}
}
