package dataplane

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
	_ "github.com/zapway/zapway/providers/deepgram"
	_ "github.com/zapway/zapway/providers/elevenlabs"
	_ "github.com/zapway/zapway/providers/gemini"
	_ "github.com/zapway/zapway/providers/openai"
	_ "github.com/zapway/zapway/providers/typesafe"
)

const (
	sentinelAudio = "SENTINEL-AUDIO-44c1"
	speechBytes   = "synthetic-speech-bytes"
)

// vendor is a fake upstream of one provider type, keeping what it was sent.
type vendor struct {
	mu     sync.Mutex
	paths  []string
	bodies []string
}

func (v *vendor) last() (path, body string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.paths) == 0 {
		return "", ""
	}
	return v.paths[len(v.paths)-1], v.bodies[len(v.bodies)-1]
}

func (v *vendor) calls() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.paths)
}

// addVendor adds a provider of type typ named slug, with one credential and one
// model "m" (upstream id "up-model") priced by override, in front of h.
func (e *env) addVendor(slug, typ, settings, override string, h http.HandlerFunc) *vendor {
	e.t.Helper()
	ctx := e.t.Context()
	v := &vendor{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		v.mu.Lock()
		v.paths = append(v.paths, r.URL.Path)
		v.bodies = append(v.bodies, string(b))
		v.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(b))
		h(w, r)
	}))
	e.t.Cleanup(srv.Close)
	p := store.Provider{OrgID: e.orgID, Slug: slug, Type: typ, Name: slug, BaseURL: srv.URL, Enabled: true}
	if settings != "" {
		p.Settings = json.RawMessage(settings)
	}
	p, err := e.st.CreateProvider(ctx, p)
	must(e.t, err)
	m := store.Model{ProviderID: p.ID, Name: "m", UpstreamID: "up-model", Enabled: true}
	if override != "" {
		m.PricingOverride = json.RawMessage(override)
	}
	_, err = e.st.CreateModel(ctx, m)
	must(e.t, err)
	id := store.NewID(store.PrefixCredential)
	ct, err := e.dec.Encrypt(secrets.NewSecret(providerSecret), secrets.CredentialAAD(id))
	must(e.t, err)
	_, err = e.st.CreateCredential(ctx, store.ProviderCredential{ID: id, ProviderID: p.ID, Label: "primary", Ciphertext: ct, KeyVersion: e.dec.KeyVersion(), Weight: 1, Enabled: true})
	must(e.t, err)
	e.rebuild()
	return v
}

func audioOK(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "audio/mpeg")
	_, _ = io.WriteString(w, speechBytes)
}

func jsonReply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

const perChar = `{"per_million_characters":15}`

func speechBody(model, extra string) string {
	b := `{"model":"` + model + `","input":"Hello there.","voice":"alloy"`
	if extra != "" {
		b += "," + extra
	}
	return b + "}"
}

// speechVendors adds the three speech providers.
func speechVendors(e *env, override string) map[string]*vendor {
	return map[string]*vendor{
		"oa": e.addVendor("oa", "openai", "", override, audioOK),
		"el": e.addVendor("el", "elevenlabs", `{"default_voice":"voice123"}`, override, audioOK),
		"dg": e.addVendor("dg", "deepgram", "", override, audioOK),
	}
}

// Swapping provider needs only a model name change, and the cost is per
// character: 12 characters at 15 USD per 1M is 180000 nano-USD.
func TestSpeechAcrossProvidersByModelName(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	vendors := speechVendors(e, perChar)
	srv := e.server()
	paths := map[string]string{"oa": "/audio/speech", "el": "/v1/text-to-speech/voice123/stream", "dg": "/v1/speak"}
	for slug, v := range vendors {
		resp := e.doPath(srv, http.MethodPost, "/v1/audio/speech", speechBody(slug+"/m", ""))
		got := readAll(t, resp.Body)
		if resp.StatusCode != 200 || got != speechBytes {
			t.Fatalf("%s: %d %s", slug, resp.StatusCode, got)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "audio/mpeg" {
			t.Errorf("%s: Content-Type %q", slug, ct)
		}
		if cost := resp.Header.Get("x-gw-cost"); cost != "0.000180000" {
			t.Errorf("%s: x-gw-cost %q", slug, cost)
		}
		if p, _ := v.last(); p != paths[slug] {
			t.Errorf("%s: upstream path %q", slug, p)
		}
		ev := e.events.next(t)
		if ev.Outcome != telemetry.OutcomeOK || ev.CostNanoUSD != 180000 || !ev.Priced || ev.Usage.Characters != 12 || ev.Trace != nil {
			t.Errorf("%s: event %+v", slug, ev)
		}
	}
	if resp := e.doPath(srv, http.MethodPost, "/v1/audio/speech", speechBody("dg/m", "")); resp.Header.Get("x-gw-warning") != "voice_ignored" {
		t.Errorf("x-gw-warning %q", resp.Header.Get("x-gw-warning"))
	} else {
		_ = readAll(t, resp.Body)
	}
}

func TestSpeechServerSentEvents(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	speechVendors(e, perChar)
	resp := e.doPath(e.server(), http.MethodPost, "/v1/audio/speech", speechBody("el/m", `"stream_format":"sse"`))
	got := readAll(t, resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), got)
	}
	var audio []byte
	var done bool
	for _, line := range strings.Split(got, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var ev struct{ Type, Audio string }
		must(t, json.Unmarshal([]byte(data), &ev))
		b, err := base64.StdEncoding.DecodeString(ev.Audio)
		must(t, err)
		audio = append(audio, b...)
		done = done || ev.Type == "speech.audio.done"
	}
	if string(audio) != speechBytes || !done {
		t.Errorf("audio %q done %v", audio, done)
	}
}

// A budget refuses speech that has no per-character price, including a model
// priced by token only.
func TestSpeechUnpricedRefusedUnderBudget(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	v := e.addVendor("oa", "openai", "", `{"input_per_mtok":1,"output_per_mtok":1}`, audioOK)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000_000, 0)
	resp := e.doPath(e.server(), http.MethodPost, "/v1/audio/speech", speechBody("oa/m", ""))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 403 || decodeErr(t, body).Error.Code != "model_unpriced" || v.calls() != 0 {
		t.Fatalf("%d %s calls %d", resp.StatusCode, body, v.calls())
	}
}

func TestSpeechBudgetCharged(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addVendor("oa", "openai", "", perChar, audioOK)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000_000, 0)
	resp := e.doPath(e.server(), http.MethodPost, "/v1/audio/speech", speechBody("oa/m", ""))
	_ = readAll(t, resp.Body)
	_ = e.events.next(t)
	if got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly).Spent; got != 180000 {
		t.Errorf("spent %d, want 180000", got)
	}
}

// A reply with no audio is not a first byte, so the next target serves.
func TestSpeechFallsBackBeforeFirstByte(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	silent := e.addVendor("a", "openai", "", perChar, func(http.ResponseWriter, *http.Request) {})
	e.addVendor("b", "deepgram", "", perChar, audioOK)
	id := e.setConfig("voice", `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`)
	e.setAlias("voice", id)
	resp := e.doPath(e.server(), http.MethodPost, "/v1/audio/speech", speechBody("voice", ""))
	got := readAll(t, resp.Body)
	if resp.StatusCode != 200 || got != speechBytes || silent.calls() != 1 || resp.Header.Get("x-gw-provider") != "b" {
		t.Fatalf("%d %s provider %q", resp.StatusCode, got, resp.Header.Get("x-gw-provider"))
	}
}

func TestSpeechGuardrailsAndValidation(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	v := e.addVendor("oa", "openai", "", perChar, audioOK)
	srv := e.server()
	for name, body := range map[string]string{
		"unknown field": speechBody("oa/m", `"extra":1`),
		"bad format":    speechBody("oa/m", `"response_format":"ogg"`),
		"too long":      `{"model":"oa/m","input":"` + strings.Repeat("a", 4097) + `"}`,
	} {
		resp := e.doPath(srv, http.MethodPost, "/v1/audio/speech", body)
		if got := readAll(t, resp.Body); resp.StatusCode != 400 {
			t.Errorf("%s: %d %s", name, resp.StatusCode, got)
		}
	}
	e.setPolicy(store.ScopeKey, e.keyID, `{"guardrails":[{"type":"blocked_words","words":["there"],"action":"block"}]}`)
	resp := e.doPath(srv, http.MethodPost, "/v1/audio/speech", speechBody("oa/m", ""))
	got := readAll(t, resp.Body)
	if resp.StatusCode != 400 || decodeErr(t, got).Error.Code != "content_blocked" || v.calls() != 0 {
		t.Errorf("%d %s calls %d", resp.StatusCode, got, v.calls())
	}
}

func audioForm(t *testing.T, audio []byte, fields ...string) (body, contentType string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for i := 0; i+1 < len(fields); i += 2 {
		must(t, w.WriteField(fields[i], fields[i+1]))
	}
	part, err := w.CreateFormFile("file", "file.wav")
	must(t, err)
	_, err = part.Write(audio)
	must(t, err)
	must(t, w.Close())
	return b.String(), w.FormDataContentType()
}

func (e *env) transcribe(srv *httptest.Server, audio []byte, fields ...string) (*reply, string) {
	e.t.Helper()
	body, ct := audioForm(e.t.(*testing.T), audio, fields...)
	resp := e.doPathCtx(context.Background(), srv, e.token, http.MethodPost, "/v1/audio/transcriptions", body, "Content-Type", ct)
	return resp, readAll(e.t, resp.Body)
}

const perMinute = `{"per_minute":0.006}`

func sttVendors(e *env) {
	e.addVendor("oa", "openai", "", perMinute, jsonReply(`{"text":"hello there","usage":{"type":"duration","seconds":90}}`))
	e.addVendor("el", "elevenlabs", "", perMinute, jsonReply(`{"text":"hello there","audio_duration_secs":90}`))
	e.addVendor("dg", "deepgram", "", perMinute, jsonReply(`{"metadata":{"duration":90},"results":{"channels":[{"alternatives":[{"transcript":"hello there"}]}]}}`))
}

// 90 seconds at 0.006 USD a minute is 0.009 USD, whichever provider serves.
func TestTranscriptionAcrossProvidersByModelName(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	sttVendors(e)
	e.setPolicy(store.ScopeKey, e.keyID, `{"tracing":true}`)
	srv := e.server()
	for _, slug := range []string{"oa", "el", "dg"} {
		resp, body := e.transcribe(srv, []byte(sentinelAudio), "model", slug+"/m")
		var out struct{ Text string }
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", slug, resp.StatusCode, body)
		}
		must(t, json.Unmarshal([]byte(body), &out))
		if out.Text != "hello there" || resp.Header.Get("x-gw-cost") != "0.009000000" {
			t.Errorf("%s: %s cost %q", slug, body, resp.Header.Get("x-gw-cost"))
		}
		ev := e.events.next(t)
		if ev.CostNanoUSD != 9_000_000 || ev.Usage.AudioMillis != 90_000 || ev.Trace != nil {
			t.Errorf("%s: event %+v", slug, ev)
		}
	}
	if strings.Contains(e.logs.String(), sentinelAudio) {
		t.Error("audio was logged")
	}
	resp, body := e.transcribe(srv, []byte("x"), "model", "dg/m", "response_format", "text")
	if resp.StatusCode != 200 || body != "hello there\n" {
		t.Errorf("text format: %d %q", resp.StatusCode, body)
	}
}

func TestTranscriptionRefusals(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{opts: Options{MaxBodyBytes: 4096}})
	v := e.addVendor("oa", "openai", "", "", jsonReply(`{"text":"x"}`))
	dg := e.addVendor("dg", "deepgram", "", perMinute, jsonReply(`{}`))
	srv := e.server()
	check := func(name string, status int, code string, audio []byte, fields ...string) {
		t.Helper()
		resp, body := e.transcribe(srv, audio, fields...)
		if resp.StatusCode != status || (code != "" && decodeErr(t, body).Error.Code != code) {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	check("too large", 413, "request_too_large", make([]byte, 8192), "model", "oa/m")
	check("unknown field", 400, "", []byte("a"), "model", "oa/m", "nope", "1")
	check("streaming", 400, "", []byte("a"), "model", "oa/m", "stream", "true")
	check("subtitle format", 400, "", []byte("a"), "model", "oa/m", "response_format", "srt")
	check("prompt the provider cannot take", 400, "upstream_bad_request", []byte("a"), "model", "dg/m", "prompt", "names")
	check("unsupported provider", 400, "unsupported_capability", []byte("a"), "model", "mock/gpt-test")

	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000_000, 0)
	check("unpriced under a budget", 403, "model_unpriced", []byte("a"), "model", "oa/m")

	e.setPolicy(store.ScopeKey, e.keyID, mailRules)
	check("unreadable by input rules", 400, "guardrail_unreadable", []byte("a"), "model", "dg/m")
	if v.calls() != 0 || dg.calls() != 0 {
		t.Errorf("a refused request reached a provider: %d, %d", v.calls(), dg.calls())
	}
}

func TestTranscriptionOutputRules(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addVendor("oa", "openai", "", perMinute,
		jsonReply(`{"text":"mail `+leakMail+`","duration":1,"segments":[{"text":"mail `+leakMail+`"}]}`))
	e.setPolicy(store.ScopeKey, e.keyID, `{"guardrails":[{"type":"pii","entities":["email"],"action":"redact","on":"output"}]}`)
	resp, body := e.transcribe(e.server(), []byte("a"), "model", "oa/m", "response_format", "verbose_json")
	if resp.StatusCode != 200 || strings.Contains(body, "jane") || !strings.Contains(body, "REDACTED") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

// With no duration from the provider the estimate is charged: 2000 bytes are
// taken as one second.
func TestTranscriptionEstimatedDuration(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addVendor("el", "elevenlabs", "", perMinute, jsonReply(`{"text":"x"}`))
	n := 120_000
	resp, body := e.transcribe(e.server(), make([]byte, n), "model", "el/m")
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	ev := e.events.next(t)
	if ev.UsageSource != telemetry.UsageEstimated || ev.CostNanoUSD != 6_000_000 {
		t.Errorf("event %s %d", ev.UsageSource, ev.CostNanoUSD)
	}
}
