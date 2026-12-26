package dataplane

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/telemetry"
)

var traceRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

func newChatEnv(t *testing.T, h http.HandlerFunc, eo envOpts) (*env, *upstreamRecorder) {
	t.Helper()
	rec := &upstreamRecorder{handler: h}
	return newEnv(t, rec, eo), rec
}

func TestChatNonStream(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{})
	srv := e.server()

	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	defer func() { _ = resp.Body.Close() }()
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if !traceRE.MatchString(resp.Header.Get("x-gw-trace-id")) {
		t.Errorf("x-gw-trace-id = %q, want 32 hex chars", resp.Header.Get("x-gw-trace-id"))
	}
	if got := resp.Header.Get("x-gw-provider"); got != "mock" {
		t.Errorf("x-gw-provider = %q, want mock", got)
	}

	var out struct {
		Model string `json:"model"`
		Usage struct {
			Prompt, Completion, Total int
		}
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	var raw map[string]json.RawMessage
	must(t, json.Unmarshal([]byte(body), &raw))
	must(t, json.Unmarshal([]byte(body), &out))
	if out.Model != "mock/gpt-test" {
		t.Errorf("model = %q, want the caller's slug", out.Model)
	}
	var u map[string]int
	must(t, json.Unmarshal(raw["usage"], &u))
	if u["prompt_tokens"] != 11 || u["completion_tokens"] != 7 || u["total_tokens"] != 18 {
		t.Errorf("usage = %v, want upstream's 11/7/18", u)
	}
	if len(out.Choices) != 1 || out.Choices[0].Message.Content != sentinelReply {
		t.Errorf("choices = %+v", out.Choices)
	}

	// The upstream saw the upstream id and the provider credential, never the virtual key.
	var upReq struct{ Model string }
	must(t, json.Unmarshal([]byte(up.lastBody()), &upReq))
	if upReq.Model != "up-gpt" {
		t.Errorf("upstream model = %q, want up-gpt", upReq.Model)
	}
	if got := up.lastAuth(); got != "Bearer "+providerSecret {
		t.Errorf("upstream Authorization = %q, want the provider credential", got)
	}
	if strings.Contains(up.lastAuth(), e.token) || strings.Contains(up.lastBody(), e.token) {
		t.Error("virtual key reached the upstream")
	}

	ev := e.events.next(t)
	if ev.Outcome != telemetry.OutcomeOK || ev.UsageSource != telemetry.UsageProvider || ev.Usage.TotalTokens != 18 {
		t.Errorf("event = %+v", ev)
	}
	if ev.TraceID != resp.Header.Get("x-gw-trace-id") || ev.Status != 200 || ev.ProviderSlug != "mock" || ev.Model != "gpt-test" {
		t.Errorf("event identity = %+v", ev)
	}
}

func TestChatNonStreamUsageEstimatedWhenMissing(t *testing.T) {
	e, _ := newChatEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":1,"model":"up-gpt","choices":[{"index":0,"message":{"role":"assistant","content":"` + sentinelReply + `"},"finish_reason":"stop"}]}`))
	}, envOpts{})
	srv := e.server()

	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	defer func() { _ = resp.Body.Close() }()
	body := readAll(t, resp.Body)
	var out struct {
		Usage map[string]int `json:"usage"`
	}
	must(t, json.Unmarshal([]byte(body), &out))
	wantP, wantC := estimateTokens(len(sentinelPrompt)), estimateTokens(len(sentinelReply))
	if out.Usage["prompt_tokens"] != wantP || out.Usage["completion_tokens"] != wantC || out.Usage["total_tokens"] != wantP+wantC {
		t.Errorf("usage = %v, want estimate %d/%d", out.Usage, wantP, wantC)
	}
	if ev := e.events.next(t); ev.UsageSource != telemetry.UsageEstimated {
		t.Errorf("UsageSource = %q, want estimated", ev.UsageSource)
	}
}

// dataLines returns the payload of each "data: " line.
func dataLines(body string) []string {
	var out []string
	for line := range strings.SplitSeq(body, "\n") {
		if p, ok := strings.CutPrefix(line, "data: "); ok {
			out = append(out, p)
		}
	}
	return out
}

func TestChatStreamPassthrough(t *testing.T) {
	release := make(chan struct{})
	e, _ := newChatEnv(t, func(w http.ResponseWriter, r *http.Request) {
		sseFrames(w, roleChunk, chunkJSON("Hel"))
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		writeFrames(w, chunkJSON("lo"), finishChunk, usageChunk, "[DONE]")
	}, envOpts{})
	srv := e.server()

	resp := e.do(srv, chatBody("mock/gpt-test", `"stream":true`))
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q", ct)
	}
	if resp.Header.Get("x-gw-provider") != "mock" || !traceRE.MatchString(resp.Header.Get("x-gw-trace-id")) {
		t.Errorf("gateway headers = %v", resp.Header)
	}

	// Two frames must arrive while the upstream is still held: that proves a
	// flush per event with no buffering.
	br := bufio.NewReader(resp.Body)
	var got []string
	for len(got) < 2 {
		line, err := br.ReadString('\n')
		must(t, err)
		if p, ok := strings.CutPrefix(line, "data: "); ok {
			got = append(got, strings.TrimSpace(p))
		}
	}
	close(release)
	restB, err := io.ReadAll(br)
	must(t, err)
	all := append(got, dataLines(string(restB))...)

	if !strings.Contains(all[0], `"role":"assistant"`) || !strings.Contains(all[1], `"content":"Hel"`) {
		t.Errorf("first frames = %q", all[:2])
	}
	if last := all[len(all)-1]; last != "[DONE]" {
		t.Errorf("last frame = %q, want [DONE]", last)
	}
	var text strings.Builder
	var sawFinish bool
	for _, f := range all {
		if f == "[DONE]" {
			continue
		}
		var c struct {
			Model   string `json:"model"`
			Choices []struct {
				Delta        struct{ Content string } `json:"delta"`
				FinishReason *string                  `json:"finish_reason"`
			} `json:"choices"`
		}
		must(t, json.Unmarshal([]byte(f), &c))
		if c.Model != "mock/gpt-test" {
			t.Errorf("chunk model = %q, want the caller's slug", c.Model)
		}
		for _, ch := range c.Choices {
			text.WriteString(ch.Delta.Content)
			if ch.FinishReason != nil && *ch.FinishReason == "stop" {
				sawFinish = true
			}
		}
	}
	if text.String() != "Hello" || !sawFinish {
		t.Errorf("text = %q, finish = %v", text.String(), sawFinish)
	}
	if ev := e.events.next(t); ev.Outcome != telemetry.OutcomeOK || !ev.Stream || ev.TTFB <= 0 {
		t.Errorf("event = %+v", ev)
	}
}

func TestChatStreamUsage(t *testing.T) {
	tests := []struct {
		name         string
		clientAsked  bool
		upstreamSent bool
		wantChunk    bool
		wantSource   telemetry.UsageSource
	}{
		{"client asked, provider reported", true, true, true, telemetry.UsageProvider},
		{"client did not ask, provider reported", false, true, false, telemetry.UsageProvider},
		{"client asked, provider omitted", true, false, true, telemetry.UsageEstimated},
		{"client did not ask, provider omitted", false, false, false, telemetry.UsageEstimated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _ := newChatEnv(t, func(w http.ResponseWriter, _ *http.Request) {
				frames := []string{roleChunk, chunkJSON("hi there"), finishChunk}
				if tt.upstreamSent {
					frames = append(frames, usageChunk)
				}
				sseFrames(w, append(frames, "[DONE]")...)
			}, envOpts{})
			srv := e.server()
			extra := `"stream":true`
			if tt.clientAsked {
				extra += `,"stream_options":{"include_usage":true}`
			}
			resp := e.do(srv, chatBody("mock/gpt-test", extra))
			defer func() { _ = resp.Body.Close() }()
			frames := dataLines(readAll(t, resp.Body))
			if len(frames) < 2 || frames[len(frames)-1] != "[DONE]" {
				t.Fatalf("frames = %q", frames)
			}
			withUsage := 0
			for _, f := range frames[:len(frames)-1] {
				if strings.Contains(f, `"usage"`) {
					withUsage++
				}
			}
			if tt.wantChunk {
				last := frames[len(frames)-2]
				if withUsage != 1 || !strings.Contains(last, `"usage"`) || !strings.Contains(last, `"choices":[]`) {
					t.Errorf("want exactly one usage chunk, last before [DONE]; frames = %q", frames)
				}
				if tt.upstreamSent && !strings.Contains(last, `"total_tokens":18`) {
					t.Errorf("usage chunk = %s, want the provider's counts", last)
				}
				if !tt.upstreamSent {
					wantP := estimateTokens(len(sentinelPrompt))
					if !strings.Contains(last, `"prompt_tokens":`+strconv.Itoa(wantP)) {
						t.Errorf("synthesised chunk = %s, want prompt_tokens %d", last, wantP)
					}
				}
			} else if withUsage != 0 {
				t.Errorf("client did not ask but got a usage chunk: %q", frames)
			}
			ev := e.events.next(t)
			if ev.UsageSource != tt.wantSource || ev.Usage.TotalTokens == 0 || ev.Outcome != telemetry.OutcomeOK {
				t.Errorf("event = %+v, want source %s", ev, tt.wantSource)
			}
			if tt.upstreamSent && ev.Usage.TotalTokens != 18 {
				t.Errorf("event usage = %+v, want provider's", ev.Usage)
			}
		})
	}
}

func TestChatStreamMidStreamError(t *testing.T) {
	e, up := newChatEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		sseFrames(w, roleChunk, chunkJSON("a"), chunkJSON("b"))
		panic(http.ErrAbortHandler) // reset the connection mid-stream
	}, envOpts{})
	srv := e.server()

	resp := e.do(srv, chatBody("mock/gpt-test", `"stream":true`))
	defer func() { _ = resp.Body.Close() }()
	frames := dataLines(readAll2(t, resp))
	if len(frames) == 0 {
		t.Fatal("no frames")
	}
	last := frames[len(frames)-1]
	if last == "[DONE]" {
		t.Fatalf("stream ended with [DONE] after an upstream failure: %q", frames)
	}
	var eb struct {
		Error struct{ Type, Code string } `json:"error"`
	}
	must(t, json.Unmarshal([]byte(last), &eb))
	if eb.Error.Code == "" || eb.Error.Type == "" {
		t.Errorf("last frame is not an error frame: %s", last)
	}
	if n := up.calls.Load(); n != 1 {
		t.Errorf("upstream called %d times, want 1 (no retry, no fallback)", n)
	}
	if ev := e.events.next(t); ev.Outcome != telemetry.OutcomeStreamError || ev.Status != 200 {
		t.Errorf("event = %+v, want stream_error", ev)
	}
}

// readAll2 reads a body that may end in a transport error and returns what
// arrived.
func readAll2(t *testing.T, resp *reply) string {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	var sb strings.Builder
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadString('\n')
		sb.WriteString(line)
		if err != nil {
			return sb.String()
		}
	}
}

func TestChatStreamClientDisconnect(t *testing.T) {
	upstreamDone := make(chan struct{})
	e, _ := newChatEnv(t, func(w http.ResponseWriter, r *http.Request) {
		sseFrames(w, roleChunk, chunkJSON("Hello partial output"))
		<-r.Context().Done() // returns only once the gateway cancels the upstream call
		close(upstreamDone)
	}, envOpts{})
	srv := e.server()

	ctx, cancel := context.WithCancel(t.Context())
	resp := e.doCtx(ctx, srv, e.token, chatBody("mock/gpt-test", `"stream":true`))
	br := bufio.NewReader(resp.Body)
	for seen := 0; seen < 2; {
		line, err := br.ReadString('\n')
		must(t, err)
		if strings.Contains(line, `"content":"Hello partial output"`) {
			seen = 2
		}
	}
	cancel()
	_ = resp.Body.Close()

	ev := e.events.next(t)
	if ev.Outcome != telemetry.OutcomeClientClosed || ev.Status != 0 {
		t.Errorf("event = %+v, want client_closed with status 0", ev)
	}
	if ev.Usage.CompletionTokens == 0 {
		t.Errorf("partial usage = %+v, want non-zero output tokens", ev.Usage)
	}
	select {
	case <-upstreamDone:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream request was not cancelled after the client left")
	}
}

func TestChatStreamOpenError(t *testing.T) {
	for _, tt := range []struct {
		name       string
		status     int
		wantStatus int
		wantCode   string
	}{
		{"429 before any frame", 429, 429, "upstream_rate_limited"},
		{"500 before any frame", 500, 502, "upstream_unavailable"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, _ := newChatEnv(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(`{"error":{"message":"nope","type":"server_error"}}`))
			}, envOpts{})
			srv := e.server()
			resp := e.do(srv, chatBody("mock/gpt-test", `"stream":true`))
			defer func() { _ = resp.Body.Close() }()
			body := readAll(t, resp.Body)
			if resp.StatusCode != tt.wantStatus {
				t.Errorf("status = %d, want %d; body %s", resp.StatusCode, tt.wantStatus, body)
			}
			if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "event-stream") {
				t.Errorf("Content-Type = %q, want JSON not SSE", ct)
			}
			if got := errCode(t, body); got != tt.wantCode {
				t.Errorf("code = %q, want %q", got, tt.wantCode)
			}
			if ev := e.events.next(t); ev.Outcome != telemetry.OutcomeError {
				t.Errorf("event = %+v", ev)
			}
		})
	}
}

func errCode(t *testing.T, body string) string {
	t.Helper()
	var eb struct {
		Error struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &eb); err != nil {
		t.Fatalf("not an error body: %q", body)
	}
	return eb.Error.Code
}

func TestChatErrorMapping(t *testing.T) {
	tests := []struct {
		name       string
		upstream   http.HandlerFunc
		opts       Options
		closeUp    bool
		wantStatus int
		wantCode   string
		check      func(*testing.T, *reply, string)
	}{
		{name: "upstream 401 is 502, never 401", upstream: status(401, ""), wantStatus: 502, wantCode: "upstream_auth_error"},
		{name: "upstream 403 is 502", upstream: status(403, ""), wantStatus: 502, wantCode: "upstream_auth_error"},
		{
			name: "upstream 429 keeps Retry-After", upstream: status(429, "7"), wantStatus: 429, wantCode: "upstream_rate_limited",
			check: func(t *testing.T, r *reply, _ string) {
				if got := r.Header.Get("Retry-After"); got != "7" {
					t.Errorf("Retry-After = %q, want 7", got)
				}
			},
		},
		{name: "upstream 500", upstream: status(500, ""), wantStatus: 502, wantCode: "upstream_unavailable"},
		{
			name: "upstream 400 forwards its message", upstream: status(400, ""), wantStatus: 400, wantCode: "upstream_bad_request",
			check: func(t *testing.T, _ *reply, body string) {
				if !strings.Contains(body, "upstream says no") {
					t.Errorf("body = %s, want the upstream message", body)
				}
			},
		},
		{name: "connection refused", upstream: okChat, closeUp: true, wantStatus: 502, wantCode: "upstream_unavailable"},
		{
			name: "request timeout is 504", opts: Options{RequestTimeout: 50 * time.Millisecond},
			upstream: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, wantStatus: 504, wantCode: "upstream_timeout",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _ := newChatEnv(t, tt.upstream, envOpts{opts: tt.opts})
			srv := e.server()
			if tt.closeUp {
				e.upstream.Close()
			}
			resp := e.do(srv, chatBody("mock/gpt-test", ""))
			defer func() { _ = resp.Body.Close() }()
			body := readAll(t, resp.Body)
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", resp.StatusCode, tt.wantStatus, body)
			}
			if got := errCode(t, body); got != tt.wantCode {
				t.Errorf("code = %q, want %q", got, tt.wantCode)
			}
			if tt.check != nil {
				tt.check(t, resp, body)
			}
			if strings.Contains(body, providerSecret) {
				t.Error("provider secret in error body")
			}
		})
	}
}

// status answers every request with the given status. For 429 the Retry-After
// header is retry; for 400 the body carries a recognisable message.
func status(code int, retry string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if retry != "" {
			w.Header().Set("Retry-After", retry)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream says no","type":"invalid_request_error","code":"x"}}`))
	}
}

func TestChatModelResolution(t *testing.T) {
	tests := []struct {
		name      string
		model     string
		wantOK    bool
		wantUpstr string
	}{
		{name: "unknown model", model: "mock/nope"},
		{name: "unknown provider", model: "nowhere/gpt-test"},
		{name: "no slash", model: "gpt-test"},
		{name: "disabled model", model: "mock/disabled-model"},
		{name: "model of a disabled provider", model: "off/any"},
		{name: "another org's provider", model: "other/theirs"},
		{name: "nested slug splits on the first slash only", model: "huggingface/meta-llama/Llama-3.1-8B", wantOK: true, wantUpstr: "meta-llama/Llama-3.1-8B"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, up := newChatEnv(t, okChat, envOpts{})
			srv := e.server()
			resp := e.do(srv, chatBody(tt.model, ""))
			defer func() { _ = resp.Body.Close() }()
			body := readAll(t, resp.Body)
			if tt.wantOK {
				if resp.StatusCode != 200 {
					t.Fatalf("status = %d: %s", resp.StatusCode, body)
				}
				var u struct{ Model string }
				must(t, json.Unmarshal([]byte(up.lastBody()), &u))
				if u.Model != tt.wantUpstr {
					t.Errorf("upstream model = %q, want %q", u.Model, tt.wantUpstr)
				}
				return
			}
			if resp.StatusCode != 404 || errCode(t, body) != "model_not_found" {
				t.Errorf("status = %d body = %s, want 404 model_not_found", resp.StatusCode, body)
			}
			if up.calls.Load() != 0 {
				t.Error("upstream was contacted for an unresolvable model")
			}
		})
	}
}

func TestChatBadRequests(t *testing.T) {
	big := `{"model":"mock/gpt-test","messages":[{"role":"user","content":"` + strings.Repeat("x", 2048) + `"}]}`
	tests := []struct {
		name       string
		body       string
		hdr        []string
		opts       Options
		wantStatus int
		wantCode   string
	}{
		{name: "invalid JSON", body: `{"model":`, wantStatus: 400, wantCode: "invalid_request"},
		{name: "empty body", body: ``, wantStatus: 400, wantCode: "invalid_request"},
		{name: "missing model", body: `{"messages":[{"role":"user","content":"hi"}]}`, wantStatus: 400, wantCode: "invalid_request"},
		{name: "empty messages", body: `{"model":"mock/gpt-test","messages":[]}`, wantStatus: 400, wantCode: "invalid_request"},
		{name: "stream is not a bool", body: `{"model":"mock/gpt-test","messages":[{"role":"user","content":"hi"}],"stream":"yes"}`, wantStatus: 400, wantCode: "invalid_request"},
		{name: "n below one", body: `{"model":"mock/gpt-test","messages":[{"role":"user","content":"hi"}],"n":0}`, wantStatus: 400, wantCode: "invalid_request"},
		{name: "body over the limit", body: big, opts: Options{MaxBodyBytes: 512}, wantStatus: 413, wantCode: "request_too_large"},
		{name: "metadata not an object", body: chatBody("mock/gpt-test", ""), hdr: []string{"x-gw-metadata", `["a"]`}, wantStatus: 400, wantCode: "invalid_metadata"},
		{name: "metadata value not a string", body: chatBody("mock/gpt-test", ""), hdr: []string{"x-gw-metadata", `{"a":1}`}, wantStatus: 400, wantCode: "invalid_metadata"},
		{name: "metadata too many keys", body: chatBody("mock/gpt-test", ""), hdr: []string{"x-gw-metadata", manyKeys(17)}, wantStatus: 400, wantCode: "invalid_metadata"},
		{name: "metadata value too long", body: chatBody("mock/gpt-test", ""), hdr: []string{"x-gw-metadata", `{"a":"` + strings.Repeat("v", 257) + `"}`}, wantStatus: 400, wantCode: "invalid_metadata"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, up := newChatEnv(t, okChat, envOpts{opts: tt.opts})
			srv := e.server()
			resp := e.do(srv, tt.body, tt.hdr...)
			defer func() { _ = resp.Body.Close() }()
			body := readAll(t, resp.Body)
			if resp.StatusCode != tt.wantStatus || errCode(t, body) != tt.wantCode {
				t.Errorf("status = %d body = %s, want %d %s", resp.StatusCode, body, tt.wantStatus, tt.wantCode)
			}
			if !traceRE.MatchString(resp.Header.Get("x-gw-trace-id")) {
				t.Error("error response has no x-gw-trace-id")
			}
			if up.calls.Load() != 0 {
				t.Error("upstream was contacted for a bad request")
			}
		})
	}
}

func manyKeys(n int) string {
	m := map[string]string{}
	for i := range n {
		m["k"+strconv.Itoa(i)] = "v"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestChatUnknownFieldsPassThrough(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{})
	e.keyPolicy(`{"extra_fields":["vendor_thing"]}`)
	srv := e.server()
	resp := e.do(srv, chatBody("mock/gpt-test", `"vendor_thing":{"a":1}`))
	_ = readAll(t, resp.Body)
	if !strings.Contains(up.lastBody(), `"vendor_thing":{"a":1}`) {
		t.Errorf("upstream body = %s, want the vendor field", up.lastBody())
	}
}

func TestChatMetadataOnEvent(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	srv := e.server()
	resp := e.do(srv, chatBody("mock/gpt-test", ""), "x-gw-metadata", `{"team":"search","env":"ci"}`)
	_ = readAll(t, resp.Body)
	ev := e.events.next(t)
	if ev.Tags["team"] != "search" || ev.Tags["env"] != "ci" || len(ev.Tags) != 2 {
		t.Errorf("Tags = %v", ev.Tags)
	}
	if ev.KeyID != e.keyID || ev.UserID != e.userID || ev.TeamID != e.teamID || ev.OrgID != e.orgID {
		t.Errorf("event ids = %+v", ev)
	}
}

func TestRequestLogRedaction(t *testing.T) {
	calls := 0
	e, _ := newChatEnv(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			okChat(w, r)
			return
		}
		http.Error(w, `{"error":{"message":"`+sentinelPrompt+` `+providerSecret+`"}}`, 500)
	}, envOpts{})
	srv := e.server()

	ok := e.do(srv, chatBody("mock/gpt-test", ""))
	_ = readAll(t, ok.Body)
	bad := e.do(srv, chatBody("mock/gpt-test", ""))
	_ = readAll(t, bad.Body)
	unauth := e.doCtx(t.Context(), srv, "gw-not-a-key", chatBody("mock/gpt-test", ""))
	_ = readAll(t, unauth.Body)

	logs := e.logs.String()
	for _, secret := range []string{sentinelPrompt, sentinelReply, e.token, providerSecret, "gw-not-a-key"} {
		if strings.Contains(logs, secret) {
			t.Errorf("log output contains %q:\n%s", secret, logs)
		}
	}
	for _, tr := range []string{ok.Header.Get("x-gw-trace-id"), bad.Header.Get("x-gw-trace-id")} {
		if !strings.Contains(logs, tr) {
			t.Errorf("no log line carries trace_id %s", tr)
		}
	}
	if !strings.Contains(logs, `"usage_source":"provider"`) || !strings.Contains(logs, `"outcome":"ok"`) {
		t.Errorf("request log lacks outcome and usage_source:\n%s", logs)
	}
}

func TestUsageEventHasNoBodies(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	srv := e.server()
	resp := e.do(srv, chatBody("mock/gpt-test", ""), "x-gw-metadata", `{"a":"b"}`)
	_ = readAll(t, resp.Body)
	b, err := json.Marshal(e.events.next(t))
	must(t, err)
	for _, s := range []string{sentinelPrompt, sentinelReply, providerSecret, e.token} {
		if strings.Contains(string(b), s) {
			t.Errorf("event JSON contains %q: %s", s, b)
		}
	}
}
