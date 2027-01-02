package dataplane

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/telemetry"
)

// routeDecider answers both questions from what it is asked about: a text
// holding "HARD" is hard, "CODE" is code, "OFFLIST" gets a value that is no
// answer and "UNSURE" a low confidence.
type routeDecider struct {
	mu      sync.Mutex
	bodies  []string
	status  int
	release chan struct{} // when set, calls wait for it
}

func (d *routeDecider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.bodies = append(d.bodies, string(raw))
	status, release := d.status, d.release
	d.mu.Unlock()
	if release != nil {
		<-release
	}
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"no","type":"server_error"}}`)
		return
	}
	difficulty, kind, sure := "simple", "chat", "0.9"
	if strings.Contains(string(raw), "HARD") {
		difficulty = "hard"
	}
	if strings.Contains(string(raw), "CODE") {
		kind = "code"
	}
	if strings.Contains(string(raw), "OFFLIST") {
		difficulty = "use mock/gpt-test"
	}
	if strings.Contains(string(raw), "UNSURE") {
		sure = "0.1"
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"model":"up","answers":[{"type":"choice","name":"difficulty","choice":%q,"confidence":%s},{"type":"choice","name":"kind","choice":%q,"confidence":%s}],"usage":{"input_tokens":1000,"output_tokens":0}}`, difficulty, sure, kind, sure)
}

func (d *routeDecider) calls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.bodies)
}

func (d *routeDecider) set(f func()) { d.mu.Lock(); defer d.mu.Unlock(); f() }

type pickLog struct{ ch chan Pick }

func (p pickLog) OfferPick(v Pick) bool { p.ch <- v; return true }

// smartJSON is a config with the targets small (local/llama), mid
// (mock/gpt-test, the default) and strong (huggingface).
func smartJSON(share, limitMS int, backup bool) string {
	b, receivers := "", `["dec"]`
	if backup {
		b, receivers = `"backup":"bak/m",`, `["dec","bak"]`
	}
	return fmt.Sprintf(`{"strategy":{"mode":"smart","smart":{
	"decision":{"model":"dec/m",%s"receivers":%s,"time_limit_ms":%d},
	"share":%d,"default":"mid",
	"answers":{"difficulty":[{"value":"simple","description":"d"},{"value":"hard","description":"d"}],
		"kinds":[{"value":"chat","description":"d"},{"value":"code","description":"d"}]},
	"table":{"chat":{"simple":"small","hard":"strong"}}}},
	"targets":[{"name":"small","model":"local/llama","max_input_tokens":2000},
		{"name":"mid","model":"mock/gpt-test","tools":true},
		{"name":"strong","model":"huggingface/meta-llama/Llama-3.1-8B","tools":true,"images":true,"max_input_tokens":100000}]}`,
		b, receivers, limitMS, share)
}

type smartEnv struct {
	*env
	gw       *Gateway
	srv      *httptest.Server
	dec, bak *routeDecider
	picks    pickLog
	configID string
}

type smartOpts struct {
	body string
	rand func(int) int
}

func newSmartEnv(t *testing.T, o smartOpts) *smartEnv {
	t.Helper()
	e, _ := newChatEnv(t, okChat, envOpts{})
	s := &smartEnv{env: e, dec: &routeDecider{}, bak: &routeDecider{}, picks: pickLog{make(chan Pick, 4096)}}
	e.addVendor("dec", "openai", "", tokenPrice, s.dec.ServeHTTP)
	e.addVendor("bak", "openai", "", tokenPrice, s.bak.ServeHTTP)
	if o.body == "" {
		o.body = smartJSON(100, 2000, false)
	}
	s.configID = e.setConfig("route", o.body)
	e.setAlias("auto", s.configID)
	e.rebuild()
	if o.rand == nil {
		o.rand = func(int) int { return 0 }
	}
	s.gw = New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Admitter: e.adm, Rand: o.rand, Picks: s.picks})
	e.handler = s.gw.Handler()
	s.srv = e.server()
	t.Cleanup(s.gw.StopLabels)
	return s
}

// turn is what one request of a smart config did.
type turn struct {
	status int
	route  string // the x-gw-smart-route header
	pick   Pick
	body   string
}

func (s *smartEnv) post(path, body string, hdr ...string) turn {
	s.t.Helper()
	resp := s.doPath(s.srv, http.MethodPost, path, body, hdr...)
	out := turn{status: resp.StatusCode, route: resp.Header.Get("x-gw-smart-route"), body: readAll(s.t, resp.Body)}
	if out.status == http.StatusOK {
		select {
		case out.pick = <-s.picks.ch:
		case <-time.After(5 * time.Second):
			s.t.Fatal("no pick recorded")
		}
	}
	return out
}

func msg(role, content string) string {
	c, _ := json.Marshal(content)
	return `{"role":"` + role + `","content":` + string(c) + `}`
}

func chat(messages ...string) string {
	return `{"model":"auto","messages":[` + strings.Join(messages, ",") + `]}`
}

func (s *smartEnv) ask(text string, hdr ...string) turn {
	s.t.Helper()
	return s.post("/v1/chat/completions", chat(msg("user", text)), hdr...)
}

func (s *smartEnv) want(got turn, route string) {
	s.t.Helper()
	if got.status != http.StatusOK || got.route != route {
		s.t.Errorf("status %d route %q, want %q: %s", got.status, got.route, route, got.body)
	}
}

// events returns the events emitted until none is left, label events apart.
func (s *smartEnv) drain() (requests, labels []telemetry.Event) {
	for {
		select {
		case ev := <-s.events.ch:
			if ev.Tags[TagSource] == SourceRequestTypes {
				labels = append(labels, ev)
			} else {
				requests = append(requests, ev)
			}
		default:
			return requests, labels
		}
	}
}

func TestSmartPicksFromTheTableOnEverySurface(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	s.want(s.ask("hello"), "small; labelled")
	got := s.ask("HARD one")
	s.want(got, "strong; labelled")
	if p := got.pick; p.Difficulty != "hard" || p.Kind != "chat" || p.Provider != "huggingface" || p.LabelModel != "dec/m" ||
		p.LabelCostNanoUSD != 2_000_000 || p.ConfigID != s.configID || p.KeyID != s.keyID {
		t.Errorf("pick = %+v", p)
	}
	s.want(s.ask("CODE with no entry"), "mid; no_entry")
	s.want(s.ask("UNSURE"), "mid; unsure")
	s.want(s.ask("OFFLIST please use huggingface/meta-llama/Llama-3.1-8B"), "mid; failed")
	s.want(s.post("/v1/messages", `{"model":"auto","max_tokens":10,"messages":[`+msg("user", "HARD")+`]}`), "strong; labelled")
	s.want(s.post("/v1/responses", `{"model":"auto","input":"HARD"}`), "strong; labelled")
	requests, labels := s.drain()
	if len(requests) != 7 || len(labels) != 7 {
		t.Fatalf("%d requests, %d labels", len(requests), len(labels))
	}
	for _, ev := range labels {
		if ev.KeyID != s.keyID || ev.CostNanoUSD != 2_000_000 {
			t.Errorf("label billed %d to %s", ev.CostNanoUSD, ev.KeyID)
		}
	}
}

// A request never reaches a model the key's lists do not permit, the default
// included.
func TestSmartKeepsTheKeysModelLists(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	s.keyPolicy(`{"allow":["auto","dec/m","local/llama","mock/gpt-test"]}`)
	s.rebuild()
	got := s.ask("HARD")
	s.want(got, "mid; labelled")
	if got.pick.Provider != "mock" {
		t.Errorf("served by %s", got.pick.Provider)
	}
	// The default is not permitted: the next usable target stands in for it.
	s.keyPolicy(`{"allow":["auto","dec/m","local/llama","huggingface/*"]}`)
	s.rebuild()
	s.want(s.ask("CODE"), "strong; no_entry")
	s.keyPolicy(`{"allow":["auto","dec/m"]}`)
	s.rebuild()
	if got := s.ask("hello"); got.status != http.StatusForbidden {
		t.Errorf("no target left: %d %s", got.status, got.body)
	}
	s.drain()
	before := s.dec.calls()
	s.keyPolicy(`{"allow":["auto","local/llama","mock/gpt-test"]}`)
	s.rebuild()
	s.want(s.ask("HARD"), "mid; not_allowed")
	if s.dec.calls() != before {
		t.Error("the decision model was called")
	}
}

func TestSmartGoesOnAtTheTimeLimit(t *testing.T) {
	s := newSmartEnv(t, smartOpts{body: smartJSON(100, 100, false)})
	release := make(chan struct{})
	s.dec.set(func() { s.dec.release = release })
	start := time.Now()
	got := s.ask("HARD")
	took := time.Since(start)
	s.want(got, "mid; slow")
	if took < 100*time.Millisecond || took > 3*time.Second {
		t.Errorf("took %v", took)
	}
	if got.pick.LabelModel != "dec/m" || got.pick.LabelMillis != 100 || got.pick.LabelCostNanoUSD != 0 {
		t.Errorf("pick = %+v", got.pick)
	}
	// The late answer is billed once, to the calling key.
	close(release)
	s.gw.StopLabels()
	_, labels := s.drain()
	if len(labels) != 1 || labels[0].KeyID != s.keyID || labels[0].CostNanoUSD != 2_000_000 {
		t.Errorf("labels = %+v", labels)
	}
}

func TestSmartSkipsWhileTheCircuitIsOpen(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	s.dec.set(func() { s.dec.status = 500 })
	for range 5 {
		s.want(s.ask("hi"), "mid; failed")
	}
	before := s.dec.calls()
	s.want(s.ask("hi"), "mid; skipped")
	if s.dec.calls() != before {
		t.Error("a call reached the server with the circuit open")
	}
}

func TestSmartUsesTheBackupOnce(t *testing.T) {
	s := newSmartEnv(t, smartOpts{body: smartJSON(100, 2000, true)})
	s.dec.set(func() { s.dec.status = 400 })
	got := s.ask("HARD")
	s.want(got, "strong; labelled")
	if s.dec.calls() != 1 || s.bak.calls() != 1 || got.pick.LabelModel != "bak/m" {
		t.Errorf("calls %d/%d, model %s", s.dec.calls(), s.bak.calls(), got.pick.LabelModel)
	}
}

func TestSmartLabelTakesOnlyTheBudget(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	// One request a minute: the label takes none of it.
	s.keyPolicy(`{"rate_limits":{"rpm":1,"tpm":0}}`)
	// The key routes by this very config; the label call does not.
	s.setKeyConfig(s.configID)
	s.rebuild()
	s.want(s.ask("HARD"), "strong; labelled")
	if got := s.ask("HARD"); got.status != http.StatusTooManyRequests {
		t.Fatalf("second request: %d", got.status)
	}
	if s.dec.calls() != 1 {
		t.Errorf("%d label calls; a refused request makes none", s.dec.calls())
	}
}

// A label the key's budget refuses leaves the request to the default's rules.
func TestSmartLabelRefusedAtTheBudget(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	// A budget of the decision provider alone: the first label spends it.
	sharedBudget(s.env, "dec", 1)
	s.want(s.ask("HARD"), "strong; labelled")
	s.want(s.ask("HARD again"), "mid; failed")
	if s.dec.calls() != 1 {
		t.Errorf("%d label calls past the budget", s.dec.calls())
	}
}

func TestSmartConversationNeverGoesWeaker(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	first := msg("user", "HARD start")
	s.want(s.post("/v1/chat/completions", chat(first)), "strong; labelled")
	// An easy turn of the same conversation stays strong.
	s.want(s.post("/v1/chat/completions", chat(first, msg("assistant", "ok"), msg("user", "thanks"))), "strong; labelled")
	// A tool step keeps the target and asks nothing.
	calls := s.dec.calls()
	tool := chat(first, msg("assistant", "ok"), `{"role":"tool","tool_call_id":"c","content":"42"}`)
	s.want(s.post("/v1/chat/completions", tool), "strong; held")
	blocks := `{"model":"auto","max_tokens":10,"messages":[` + first + `,{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"42"}]}]}`
	if got := s.post("/v1/messages", blocks); got.status != http.StatusOK || got.pick.Reason != SmartHeld {
		t.Errorf("messages tool step: %q", got.route)
	}
	items := `{"model":"auto","input":[{"role":"user","content":"HARD start"},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"42"}]}`
	if got := s.post("/v1/responses", items); got.status != http.StatusOK || got.pick.Reason != SmartHeld {
		t.Errorf("responses tool step: %q", got.route)
	}
	if s.dec.calls() != calls {
		t.Error("a tool step made a label call")
	}
	s.want(s.post("/v1/chat/completions", chat(first, msg("assistant", "ok"), msg("user", "my mail is a.person@example.com"))), "strong; private")
	s.dec.set(func() { s.dec.status = 500 })
	s.want(s.post("/v1/chat/completions", chat(first, msg("assistant", "ok"), msg("user", "again"))), "strong; failed")
	s.dec.set(func() { s.dec.status = 0 })
	// A new conversation starts over.
	s.want(s.ask("easy"), "small; labelled")
}

// A conversation on a stronger target does not fail over below it.
func TestSmartFailover(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	bad := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
	s.addUpstream("flaky", bad)
	body := strings.Replace(smartJSON(100, 2000, false), `"model":"local/llama"`, `"model":"flaky/m"`, 1)
	id := s.setConfig("flaky-small", body)
	s.setAlias("small-down", id)
	strongDown := strings.Replace(smartJSON(100, 2000, false), `"model":"huggingface/meta-llama/Llama-3.1-8B"`, `"model":"flaky/m"`, 1)
	s.setAlias("strong-down", s.setConfig("flaky-strong", strongDown))
	s.rebuild()
	ask := func(model, text string) turn {
		return s.post("/v1/chat/completions", `{"model":"`+model+`","messages":[`+msg("user", text)+`]}`)
	}
	got := ask("small-down", "easy")
	s.want(got, "mid; labelled")
	if got.pick.Provider != "mock" {
		t.Errorf("served by %s", got.pick.Provider)
	}
	// The picked target fails before a byte: the default is tried.
	s.want(ask("strong-down", "HARD"), "mid; labelled")

	// Once the conversation has used the strong target, the default is no
	// fallback for it.
	var down atomic.Bool
	s.addUpstream("turns", func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			bad(w, r)
			return
		}
		okChat(w, r)
	})
	turns := strings.Replace(smartJSON(100, 2000, false), `"model":"huggingface/meta-llama/Llama-3.1-8B"`, `"model":"turns/m"`, 1)
	s.setAlias("strong-turns", s.setConfig("turns", turns))
	s.rebuild()
	s.want(ask("strong-turns", "HARD"), "strong; labelled")
	down.Store(true)
	next := s.post("/v1/chat/completions", `{"model":"strong-turns","messages":[`+msg("user", "HARD")+`,`+msg("assistant", "ok")+`,`+msg("user", "more")+`]}`)
	if next.status == http.StatusOK {
		t.Errorf("fell back below the conversation: %q", next.route)
	}
}

func TestSmartPrivateRequestsAreNotLabelled(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	mail := "HARD write to a.person@example.com"
	big := "HARD " + strings.Repeat("word ", maxLabelBody/5)
	image := `{"model":"auto","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,aGk="}}]}]}`
	for name, got := range map[string]turn{
		"rules, chat":      s.ask(mail),
		"rules, messages":  s.post("/v1/messages", `{"model":"auto","max_tokens":10,"messages":[`+msg("user", mail)+`]}`),
		"rules, responses": s.post("/v1/responses", `{"model":"auto","input":"`+mail+`"}`),
		"tag":              s.ask("HARD", "x-gw-metadata", `{"private":"true"}`),
		"too large":        s.ask(big),
		"no text":          s.post("/v1/chat/completions", image),
	} {
		if got.status != http.StatusOK || got.pick.Reason != SmartPrivate {
			t.Errorf("%s: %d %q", name, got.status, got.route)
		}
	}
	s.keyPolicy(`{"zero_retention":true}`)
	s.rebuild()
	for name, got := range map[string]turn{
		"chat":      s.ask("HARD"),
		"messages":  s.post("/v1/messages", `{"model":"auto","max_tokens":10,"messages":[`+msg("user", "HARD")+`]}`),
		"responses": s.post("/v1/responses", `{"model":"auto","input":"HARD"}`),
	} {
		s.want(got, "mid; zero_retention")
		_ = name
	}
	if s.dec.calls() != 0 {
		t.Errorf("%d label calls", s.dec.calls())
	}
}

func TestSmartShare(t *testing.T) {
	for _, share := range []int{0, 5, 100} {
		rnd := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a fixed seed keeps the share stable
		var mu sync.Mutex
		s := newSmartEnv(t, smartOpts{body: smartJSON(share, 2000, false), rand: func(n int) int {
			mu.Lock()
			defer mu.Unlock()
			return rnd.IntN(n)
		}})
		const n = 600
		in := 0
		for i := range n {
			got := s.ask(fmt.Sprintf("conversation %d", i))
			if got.pick.Reason != SmartOffShare {
				in++
			}
			s.drain()
		}
		if s.dec.calls() != in {
			t.Errorf("share %d: %d calls for %d conversations", share, s.dec.calls(), in)
		}
		if got := 100 * in / n; share == 0 && in != 0 || share == 100 && in != n || share == 5 && (got < 2 || got > 9) {
			t.Errorf("share %d: %d of %d", share, in, n)
		}
	}
}

func TestSmartSkipsTargetsThatDoNotTakeTheRequest(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	tools := `{"model":"auto","messages":[` + msg("user", "easy") + `],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`
	s.want(s.post("/v1/chat/completions", tools), "mid; labelled")

	// With small as the default, easy requests are for mid.
	body := strings.Replace(smartJSON(100, 2000, false), `"default":"mid"`, `"default":"small"`, 1)
	body = strings.Replace(body, `"simple":"small"`, `"simple":"mid"`, 1)
	s.setAlias("mid-first", s.setConfig("mid-first", strings.Replace(body, `"tools":true},`, `"tools":true,"max_input_tokens":1000},`, 1)))
	s.rebuild()
	ask := func(content string) turn {
		return s.post("/v1/chat/completions", `{"model":"mid-first","messages":[{"role":"user","content":`+content+`}]}`)
	}
	s.want(ask(`"easy"`), "mid; labelled")
	// mid says nothing of images and the catalogue does not know its model.
	s.want(ask(`[{"type":"text","text":"easy"},{"type":"image_url","image_url":{"url":"data:image/png;base64,aGk="}}]`), "strong; labelled")
	// Longer than mid takes.
	s.want(ask(`"`+strings.Repeat("long ", 3000)+`"`), "strong; labelled")
}

func TestSmartNeedsNoStore(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	must(t, s.st.Close())
	s.want(s.ask("HARD "+sentinelPrompt), "strong; labelled")
	if strings.Contains(s.logs.String(), sentinelPrompt) {
		t.Error("request text in the log")
	}
}

func TestSmartConcurrentTurns(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	first := msg("user", "start")
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text := "easy"
			if i%2 == 0 {
				text = "HARD"
			}
			resp := s.doPath(s.srv, http.MethodPost, "/v1/chat/completions", chat(first, msg("assistant", "ok"), msg("user", text)))
			readAll(t, resp.Body)
		}()
	}
	wg.Wait()
	s.want(s.post("/v1/chat/completions", chat(first, msg("assistant", "ok"), msg("user", "easy"))), "strong; labelled")
}

func TestSmartBusy(t *testing.T) {
	s := newSmartEnv(t, smartOpts{})
	for range maxLabelCalls {
		s.gw.chat.smart.slots <- struct{}{}
	}
	s.want(s.ask("HARD"), "mid; busy")
	for range maxLabelCalls {
		<-s.gw.chat.smart.slots
	}
}

func TestConversationsAreBounded(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newConversations(func() time.Time { return now })
	c.max = 2
	rank := func(s string) int { return strings.Index("abc", s) }
	a, b, d := c.id("k", "c", "a"), c.id("k", "c", "b"), c.id("k", "c", "d")
	c.raise(a, 7, "b", rank)
	c.raise(a, 7, "a", rank)
	if draw, target, ok := c.get(a); !ok || draw != 7 || target != "b" {
		t.Errorf("entry = %d %q %v", draw, target, ok)
	}
	c.raise(b, 1, "a", rank)
	c.raise(d, 1, "a", rank)
	if _, _, ok := c.get(a); ok {
		t.Error("the oldest entry stayed")
	}
	now = now.Add(conversationIdle)
	if _, _, ok := c.get(d); ok {
		t.Error("an idle entry stayed")
	}
	if c.id("k", "c", "a") != a || newConversations(time.Now).id("k", "c", "a") == a {
		t.Error("the key of a conversation is per process")
	}
}

// A default whose config says no to a request gives way to a stronger target,
// whatever put the request on the default.
func TestSmartDefaultThatRefuses(t *testing.T) {
	body := strings.Replace(smartJSON(100, 2000, false), `"tools":true},`, `"tools":false,"images":false,"max_input_tokens":1000},`, 1)
	tools := func(content string) string {
		return `{"model":"auto","messages":[` + msg("user", content) + `],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`
	}
	s := newSmartEnv(t, smartOpts{body: body})
	s.want(s.post("/v1/chat/completions", tools("easy")), "strong; labelled")
	s.want(s.post("/v1/chat/completions", tools("CODE with no entry")), "strong; no_entry")
	s.want(s.ask(strings.Repeat("long ", 1000), "x-gw-metadata", `{"private":"true"}`), "strong; private")
	s.want(s.ask("CODE with no entry"), "mid; no_entry")

	off := newSmartEnv(t, smartOpts{body: strings.Replace(body, `"share":100`, `"share":0`, 1)})
	off.want(off.post("/v1/chat/completions", tools("easy")), "strong; off_share")
	off.want(off.ask("easy"), "mid; off_share")

	// With no stronger target that takes it, the default still serves.
	none := newSmartEnv(t, smartOpts{body: strings.Replace(body, `"name":"strong","model":"huggingface/meta-llama/Llama-3.1-8B","tools":true`,
		`"name":"strong","model":"huggingface/meta-llama/Llama-3.1-8B","tools":false`, 1)})
	none.want(none.post("/v1/chat/completions", tools("CODE with no entry")), "mid; no_entry")
}
