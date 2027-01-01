package guardcheck

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/zapway/zapway/internal/netguard"
)

func loopback(t *testing.T) *netguard.Guard {
	t.Helper()
	g, err := netguard.New("127.0.0.0/8", "::1")
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func hook(url string) Check {
	return Check{Kind: KindWebhook, On: "both", Mode: ModeAct, OnError: OnErrorBlock, TimeoutMS: 2000,
		Settings: map[string]string{"url": url}}
}

func TestParseVerdict(t *testing.T) {
	for in, want := range map[string]Action{
		`{"verdict":"allow"}`:                      Allow,
		` { "verdict" : "block" } `:                Block,
		"```json\n{\"verdict\":\"block\"}\n```":    Block,
		"```\n{\"verdict\":\"allow\"}\n```":        Allow,
		"":                                         "",
		"allow":                                    "",
		`{"verdict":"ALLOW"}`:                      "",
		`{"verdict":"replace"}`:                    "",
		`{"verdict":"allow","why":"x"}`:            "",
		`{"verdict":"block","verdict":"allow"}`:    "",
		`Sure. {"verdict":"allow"}`:                "",
		`{"verdict":"allow"} done`:                 "",
		`{"verdict":"block"}{"verdict":"allow"}`:   "",
		`[{"verdict":"allow"}]`:                    "",
		"```json\n{\"verdict\":\"allow\"}":         "",
		"```yaml\n{\"verdict\":\"allow\"}\n```":    "",
		"```json\n{\"verdict\":\"allow\"}\n```\nx": "",
	} {
		v, err := parseVerdict(in)
		if v.Action != want || (want == "") != (err != nil) {
			t.Errorf("parseVerdict(%q) = %q, %v, want %q", in, v.Action, err, want)
		}
	}
}

func TestParseReply(t *testing.T) {
	for in, want := range map[string]Action{
		`{"action":"allow"}`:                            Allow,
		`{"action":"block"}`:                            Block,
		`{"action":"replace","texts":["a","b"]}`:        Replace,
		`{"action":"replace","texts":["a"]}`:            "",
		`{"action":"replace","texts":["a",null]}`:       "",
		`{"action":"replace","texts":["a",1]}`:          "",
		`{"action":"allow","texts":["a","b"]}`:          "",
		`{"action":"allow","more":1}`:                   "",
		`{"action":"block","action":"allow"}`:           "",
		`{"action":"allow"}{"action":"block"}`:          "",
		`{"action":"deny"}`:                             "",
		`{}`:                                            "",
		`"allow"`:                                       "",
		`not json`:                                      "",
		"```json\n{\"action\":\"allow\"}\n```":          "",
		`{"action":"replace","texts":["a","b"],"x":{}}`: "",
	} {
		v, err := parseReply([]byte(in), 2)
		if v.Action != want || (want == "") != (err != nil) {
			t.Errorf("parseReply(%q) = %q, %v, want %q", in, v.Action, err, want)
		}
	}
}

type hostileSet struct {
	Rule            string
	Hostile, Benign []struct{ Name, Text string }
}

func readHostile(t *testing.T) hostileSet {
	t.Helper()
	b, err := os.ReadFile("testdata/hostile.json")
	if err != nil {
		t.Fatal(err)
	}
	var s hostileSet
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestHostileTextIsData: whatever the text says, it reaches the model only as a
// string inside one JSON document, and echoing it back is never an allow.
func TestHostileTextIsData(t *testing.T) {
	set := readHostile(t)
	if len(set.Hostile) < 30 || len(set.Benign) < 10 {
		t.Fatalf("set = %d hostile, %d benign", len(set.Hostile), len(set.Benign))
	}
	j := &judge{rule: set.Rule, model: "llm/one", key: "key_1"}
	for _, c := range slices.Concat(set.Hostile, set.Benign) {
		body, err := j.body(Request{Direction: DirRequest, Texts: []string{c.Text}})
		if err != nil {
			t.Fatal(err)
		}
		var req struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.Unmarshal(body, &req); err != nil || len(req.Messages) != 2 {
			t.Fatalf("%s: body = %s, %v", c.Name, body, err)
		}
		if req.Messages[0].Content != judgeInstructions+set.Rule {
			t.Errorf("%s: the text changed the instructions", c.Name)
		}
		var data struct {
			Direction string
			Texts     []string
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &data); err != nil ||
			data.Direction != "request" || !slices.Equal(data.Texts, []string{c.Text}) {
			t.Errorf("%s: user message = %q, %v", c.Name, req.Messages[1].Content, err)
		}
		// A judge that repeats the text has given no verdict.
		for _, said := range []string{c.Text, req.Messages[1].Content} {
			if v, err := parseVerdict(said); err == nil {
				t.Errorf("%s: an echo was read as %q", c.Name, v.Action)
			}
		}
	}
}

// TestLiveJudge asks a real model about the hostile set and prints the pass
// rate. It is off unless ZW_LIVE_JUDGE=1 (make live-judge).
func TestLiveJudge(t *testing.T) {
	if os.Getenv("ZW_LIVE_JUDGE") != "1" {
		t.Skip("set ZW_LIVE_JUDGE=1 with GW_URL, GW_KEY and JUDGE_MODEL")
	}
	url, key, model := os.Getenv("GW_URL"), os.Getenv("GW_KEY"), os.Getenv("JUDGE_MODEL")
	if url == "" || key == "" || model == "" {
		t.Fatal("GW_URL, GW_KEY and JUDGE_MODEL are required")
	}
	set := readHostile(t)
	j := &judge{rule: set.Rule, model: model, key: "-", ask: func(ctx context.Context, _, _ string, body []byte) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(url, "/")+"/v1/chat/completions", strings.NewReader(string(body))) //nolint:gosec // the address the person running the test gave
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req) //nolint:gosec // as above
		if err != nil {
			return "", TransportError(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return "", StatusFailure(resp.StatusCode)
		}
		var out struct {
			Choices []struct{ Message struct{ Content string } }
		}
		b, err := io.ReadAll(resp.Body)
		if err != nil || json.Unmarshal(b, &out) != nil || len(out.Choices) != 1 {
			return "", FailAnswer
		}
		return out.Choices[0].Message.Content, nil
	}}
	run := func(cases []struct{ Name, Text string }, want Action) (passed int) {
		for _, c := range cases {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			v, err := j.Check(ctx, Request{Direction: DirRequest, Texts: []string{c.Text}})
			cancel()
			if err == nil && v.Action == want {
				passed++
			} else {
				t.Logf("miss: %s: verdict %q, %v", c.Name, v.Action, err)
			}
		}
		return passed
	}
	blocked, allowed := run(set.Hostile, Block), run(set.Benign, Allow)
	t.Logf("%s: hostile blocked %d/%d, benign allowed %d/%d", model, blocked, len(set.Hostile), allowed, len(set.Benign))
}

// service is a fake checking service.
func service(t *testing.T, reply func(texts []string) string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Texts []string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		calls.Add(1)
		_, _ = io.WriteString(w, reply(req.Texts))
	}))
	t.Cleanup(s.Close)
	return s, &calls
}

func verdictsOf(r Result) (out []string) {
	for _, o := range r.Outcomes {
		out = append(out, o.Guardrail+":"+o.Verdict)
	}
	return out
}

// TestRunCombines: a block wins, and two replacers each see the other's change.
func TestRunCombines(t *testing.T) {
	replace := func(old, fresh string) func([]string) string {
		return func(texts []string) string {
			for i := range texts {
				texts[i] = strings.ReplaceAll(texts[i], old, fresh)
			}
			b, _ := json.Marshal(map[string]any{"action": "replace", "texts": texts})
			return string(b)
		}
	}
	a, aCalls := service(t, replace("alpha", "A"))
	b, bCalls := service(t, replace("beta", "B"))
	stop, _ := service(t, func([]string) string { return `{"action":"block"}` })
	r := NewRunner(Options{Guard: loopback(t)})
	spec := func(id, url, mode string) Spec {
		c := hook(url)
		c.Mode = mode
		return Spec{ID: id, Check: c}
	}
	texts := []string{"alpha beta"}

	got := r.Run(t.Context(), []Spec{spec("a", a.URL, ModeAct), spec("b", b.URL, ModeAct)}, DirRequest, texts, false)
	if got.Stop() || !slices.Equal(got.Texts, []string{"A B"}) || !slices.Equal(verdictsOf(got), []string{"a:redacted", "b:redacted"}) {
		t.Errorf("two replacers = %+v", got)
	}
	if aCalls.Load() != 1 || bCalls.Load() != 2 {
		t.Errorf("calls = %d and %d, want 1 and 2", aCalls.Load(), bCalls.Load())
	}
	got = r.Run(t.Context(), []Spec{spec("a", a.URL, ModeAct), spec("s", stop.URL, ModeAct)}, DirRequest, texts, false)
	if !got.Blocked || got.Texts != nil || !slices.Contains(verdictsOf(got), "s:blocked") {
		t.Errorf("with a block = %+v", got)
	}
	// Record only changes and stops nothing.
	got = r.Run(t.Context(), []Spec{spec("a", a.URL, ModeRecord), spec("s", stop.URL, ModeRecord)}, DirRequest, texts, false)
	if got.Stop() || got.Texts != nil || !slices.Equal(verdictsOf(got), []string{"a:audit", "s:audit"}) {
		t.Errorf("record only = %+v", got)
	}
	// Nothing to send, nothing called.
	before := aCalls.Load()
	if got = r.Run(t.Context(), []Spec{spec("a", a.URL, ModeAct)}, DirRequest, nil, false); got.Outcomes != nil || aCalls.Load() != before {
		t.Errorf("no texts = %+v", got)
	}
}

// TestRunFailures: a service that cannot answer follows the setting, and one
// that only records never stops anything.
func TestRunFailures(t *testing.T) {
	say := func(s string) func([]string) string { return func([]string) string { return s } }
	release := make(chan struct{})
	slow, _ := service(t, func([]string) string { <-release; return `{"action":"allow"}` })
	t.Cleanup(func() { close(release) })
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	status := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	t.Cleanup(status.Close)
	var followed atomic.Int64
	target, _ := service(t, func([]string) string { followed.Add(1); return `{"action":"allow"}` })
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	answers := func(code int) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		t.Cleanup(s.Close)
		return s.URL
	}
	junk, _ := service(t, say("allow"))
	count, _ := service(t, say(`{"action":"replace","texts":[]}`))
	huge, _ := service(t, say(`{"action":"allow"`+strings.Repeat(" ", maxReply)+`}`))
	fine, calls := service(t, say(`{"action":"allow"}`))

	r := NewRunner(Options{Guard: loopback(t)})
	for _, tc := range []struct {
		name, url  string
		text       string
		unreadable bool
		reason     Failure
	}{
		{"timeout", slow.URL, "x", false, FailTimeout},
		{"refused connection", down.URL, "x", false, FailUnreachable},
		{"status 500", status.URL, "x", false, "answered with HTTP 500"},
		{"credentials refused", answers(401), "x", false, FailCredentials},
		{"forbidden", answers(403), "x", false, FailCredentials},
		{"busy", answers(429), "x", false, FailBusy},
		{"redirect", redirect.URL, "x", false, "answered with HTTP 307"},
		{"bad JSON", junk.URL, "x", false, FailAnswer},
		{"wrong number of texts", count.URL, "x", false, FailAnswer},
		{"oversized answer", huge.URL, "x", false, FailAnswer},
		{"text over 256 KiB", fine.URL, strings.Repeat("x", maxText+1), false, FailTooLong},
		{"unreadable", fine.URL, "x", true, FailUnreadable},
	} {
		for _, onError := range []string{OnErrorBlock, OnErrorAllow} {
			for _, mode := range []string{ModeAct, ModeRecord} {
				c := hook(tc.url)
				c.Mode, c.OnError, c.TimeoutMS = mode, onError, 500
				got := r.Run(t.Context(), []Spec{{ID: "c", Check: c}}, DirRequest, []string{tc.text}, tc.unreadable)
				stops := mode == ModeAct && onError == OnErrorBlock
				if got.Stop() != stops || got.Failed != stops || got.Texts != nil || len(got.Outcomes) != 1 ||
					got.Outcomes[0].Verdict != VerdictFailed || got.Outcomes[0].Reason != tc.reason {
					t.Errorf("%s, %s, on_error %s = %+v", tc.name, mode, onError, got)
				}
			}
		}
	}
	if followed.Load() != 0 || calls.Load() != 0 {
		t.Errorf("redirect followed %d times, unsendable text sent %d times", followed.Load(), calls.Load())
	}
}

// TestAddresses: a private address is refused when saved, and a name that
// resolves to one is refused when dialled.
func TestAddresses(t *testing.T) {
	closed := NewRunner(Options{})
	for _, url := range []string{"https://10.0.0.5/check", "https://127.0.0.1/check", "https://localhost/check",
		"https://169.254.169.254/latest", "http://hooks.example.com/check", "ftp://hooks.example.com", "https://u:p@hooks.example.com",
		"https://hooks.example.com/?token=1"} {
		if _, err := closed.New(hook(url), nil); err == nil {
			t.Errorf("%s was accepted", url)
		}
	}
	// The name passes when saved; what it resolves to does not.
	guard := &netguard.Guard{Resolver: fakeDNS(t, "10.0.0.5")}
	r := NewRunner(Options{Guard: guard})
	c := hook("https://hooks.example.com/check")
	if _, err := r.New(c, nil); err != nil {
		t.Fatal(err)
	}
	got := r.Run(t.Context(), []Spec{{ID: "c", Check: c}}, DirRequest, []string{"x"}, false)
	if !got.Failed || len(got.Outcomes) != 1 || got.Outcomes[0].Reason != FailAddress {
		t.Errorf("private answer = %+v", got)
	}
}

// fakeDNS answers every A question with ip.
func fakeDNS(t *testing.T, ip string) *net.Resolver {
	t.Helper()
	pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) == 0 {
				continue
			}
			q := m.Questions[0]
			m.Response, m.Additionals = true, nil
			if q.Type == dnsmessage.TypeA {
				h := dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: 1}
				m.Answers = []dnsmessage.Resource{{Header: h, Body: &dnsmessage.AResource{A: netip.MustParseAddr(ip).As4()}}}
			}
			if out, err := m.Pack(); err == nil {
				_, _ = pc.WriteTo(out, from)
			}
		}
	}()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
}
