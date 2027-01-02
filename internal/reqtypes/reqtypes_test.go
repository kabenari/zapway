package reqtypes

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/reqtypes/ask"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

// The caller has its reply while the decision model is still thinking.
func TestLabelsArriveWithoutDelayingTheRequest(t *testing.T) {
	e := newTestEnv(t)
	e.d.release, e.d.arrived = make(chan struct{}), make(chan struct{}, 1)
	e.w.Start(t.Context())
	t.Cleanup(e.w.Stop)
	var once bool
	t.Cleanup(func() {
		if !once {
			close(e.d.release)
		}
	})
	e.send(chat("hello"))
	<-e.d.arrived // the call is open and the reply has long returned
	e.send(chat("hello again"))
	once = true
	close(e.d.release)
	ev := e.event()
	if ev.KeyID != e.payKeyID {
		t.Fatalf("label call event = %+v", ev)
	}
}

func TestLabelRowAndBilling(t *testing.T) {
	e := newTestEnv(t)
	// The pay key is itself switched on: its label calls are still not labelled.
	e.settings.KeyIDs = []string{e.keyID, e.payKeyID}
	e.reload()
	sent := e.send(chat("Translate hello"))
	e.waitQueued(1)
	e.drain()
	ev := e.event()
	if ev.KeyID != e.payKeyID || ev.Tags[dataplane.TagSource] != dataplane.SourceRequestTypes || ev.ProviderSlug != "dec" {
		t.Errorf("label call event = %+v", ev)
	}
	if len(e.w.queue) != 0 {
		t.Error("the label call was offered for labelling")
	}
	rows := e.labels()
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	r := rows[0]
	if r.Status != store.LabelLabelled || r.Difficulty != "simple" || r.Kind != "chat" || r.DifficultyConfidence != 0.9 ||
		r.KeyID != e.keyID || r.Provider != "chat" || r.Model != "m" || r.CostNanoUSD != sent.CostNanoUSD ||
		r.LabelModel != "dec/m" || r.LabelCostNanoUSD != ev.CostNanoUSD || ev.CostNanoUSD == 0 {
		t.Errorf("row = %+v", r)
	}
	if got := e.spent(); got != ev.CostNanoUSD {
		t.Errorf("cap spend = %d, want the billed %d", got, ev.CostNanoUSD)
	}
}

// Changing the decision model is the only change needed to use another provider.
func TestAnotherDecisionModel(t *testing.T) {
	e := newTestEnv(t)
	for _, model := range []string{"dec/m", "ts/m"} {
		e.settings.Model = model
		e.reload()
		got, private, err := e.w.Try(t.Context(), e.settings, "What is 2+2?")
		if err != nil || private || got.Difficulty != "simple" || got.Kind != "chat" || got.Model != model {
			t.Fatalf("%s: %+v %v %v", model, got, private, err)
		}
	}
}

func TestPrivateAndUnreadableNeverSent(t *testing.T) {
	const mail = "someone@example.com"
	secret := "AKIA" + "IOSFODNN7EXAMPLE"
	long := strings.Repeat("word ", 2000)
	bodies := map[string]string{
		"personal data":        chat("mail " + mail),
		"a secret":             chat("key " + secret),
		"past the sent part":   chat(long + mail),
		"in the system prompt": `{"messages":[{"role":"system","content":"` + long + mail + `"},{"role":"user","content":"hi"}]}`,
		"in an old message":    `{"messages":[{"role":"user","content":"` + mail + `"},{"role":"user","content":"a"},{"role":"user","content":"b"},{"role":"user","content":"c"},{"role":"user","content":"d"},{"role":"user","content":"e"}]}`,
		"in a reply":           `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"` + mail + `"}]}`,
		"in a tool result":     `{"messages":[{"role":"user","content":"hi"},{"role":"tool","tool_call_id":"1","content":"` + secret + `"}]}`,
		"unreadable":           `{"messages":`,
		"no user text":         `{"messages":[{"role":"system","content":"hi"}]}`,
	}
	e := newTestEnv(t)
	for name, body := range bodies {
		e.w.label(t.Context(), dataplane.LabelSample{OrgID: e.orgID, KeyID: e.keyID, Surface: "chat_completions", Body: []byte(body)})
		rows := e.labels()
		if r := rows[len(rows)-1]; r.Status != store.LabelPrivate || r.Difficulty != "" {
			t.Errorf("%s: row = %+v", name, r)
		}
	}
	if n := len(e.d.calls()); n != 0 {
		t.Fatalf("the decision model was called %d times", n)
	}
	if len(e.labels()) != len(bodies) || e.spent() != 0 {
		t.Errorf("rows = %d, spent = %d", len(e.labels()), e.spent())
	}
}

// A sample waiting when the settings change is dropped.
func TestNeverSentOnceSwitchedOff(t *testing.T) {
	for name, off := range map[string]func(e *env){
		"off":            func(e *env) { e.settings.Enabled = false; e.reload() },
		"key taken off":  func(e *env) { e.settings.KeyIDs = nil; e.reload() },
		"zero retention": func(e *env) { e.policy(e.keyID, `"zero_retention":true`); e.rebuild() },
	} {
		e := newTestEnv(t)
		e.send(chat("hi"))
		e.waitQueued(1)
		off(e)
		e.drain()
		if len(e.d.calls()) != 0 || len(e.labels()) != 0 {
			t.Errorf("%s: sent", name)
		}
	}
}

func TestOnlyUserTextAndSystemStartAreSent(t *testing.T) {
	body := `{"messages":[{"role":"system","content":"` + strings.Repeat("s", 500) + `SYSTEMTAIL"},` +
		`{"role":"user","content":"OLDEST"},{"role":"user","content":"EARLY1"},{"role":"user","content":"EARLY2"},{"role":"user","content":"EARLY3"},` +
		`{"role":"assistant","content":"REPLYTEXT"},{"role":"tool","tool_call_id":"1","content":"TOOLRESULT"},` +
		`{"role":"user","content":[{"type":"text","text":"LAST"},{"type":"image_url","image_url":{"url":"data:image/png;base64,IMAGEDATA"}}]}]}`
	got, ok := ask.Text("chat_completions", []byte(body))
	if !ok {
		t.Fatal("private")
	}
	for _, want := range []string{"LAST", "EARLY1", "EARLY2", "EARLY3", "sss"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	for _, not := range []string{"OLDEST", "SYSTEMTAIL", "REPLYTEXT", "TOOLRESULT", "IMAGEDATA"} {
		if strings.Contains(got, not) {
			t.Errorf("%s was sent: %s", not, got)
		}
	}
	long, ok := ask.Text("chat_completions", []byte(chat(strings.Repeat("é ", 5000))))
	if n := len([]rune(long)); !ok || n > ask.MaxInput || n < 3900 {
		t.Errorf("length = %d", n)
	}
}

// Two workers over one store never spend past the cap.
func TestDailyCapOverTwoWorkers(t *testing.T) {
	e := newTestEnv(t)
	one, _, err := e.w.Try(t.Context(), e.settings, "hi there")
	if err != nil {
		t.Fatal(err)
	}
	e.settings.DailyCapNanoUSD = 20 * one.CostNanoUSD
	e.reload()
	other := New(Options{Store: e.st, Snapshots: e.snaps})
	other.SetGateway(e.gw)
	body := []byte(chat("hi there"))
	for range 30 {
		for _, w := range []*Worker{e.w, other} {
			if !w.Offer(dataplane.LabelSample{OrgID: e.orgID, KeyID: e.keyID, Surface: "chat_completions", Body: body}) {
				t.Fatal("dropped")
			}
		}
	}
	e.w.Start(t.Context())
	other.Start(t.Context())
	done := func() int64 { _, a := e.w.Counters(); _, b := other.Counters(); return a + b }
	deadline := time.After(30 * time.Second)
	for int(done())+len(e.labels()) < 60 {
		select {
		case <-e.events.ch:
		case <-time.After(10 * time.Millisecond): // only to look again
		case <-deadline:
			t.Fatalf("capped %d, rows %d", done(), len(e.labels()))
		}
	}
	e.w.Stop()
	other.Stop()
	billed := one.CostNanoUSD
	for _, r := range e.labels() {
		billed += r.LabelCostNanoUSD
	}
	if billed > e.settings.DailyCapNanoUSD || e.spent() != billed || done() == 0 || len(e.labels()) == 0 {
		t.Errorf("billed = %d, spent = %d, cap = %d, capped = %d", billed, e.spent(), e.settings.DailyCapNanoUSD, done())
	}
}

func TestBackupUsedOnceThenFailed(t *testing.T) {
	e := newTestEnv(t)
	e.settings.Backup = "ts/m"
	e.reload()
	// The main model answers off the list; the backup is good.
	e.d.answer = func() func(string) (string, string) {
		n := 0
		return func(string) (string, string) {
			if n++; n == 1 {
				return "impossible", "chat"
			}
			return "hard", "code"
		}
	}()
	e.send(chat("fix it"))
	e.waitQueued(1)
	e.drain()
	r := e.labels()[0]
	if r.Status != store.LabelLabelled || r.LabelModel != "ts/m" || r.Difficulty != "hard" || len(e.d.calls()) != 2 {
		t.Fatalf("row = %+v, calls = %d", r, len(e.d.calls()))
	}
	first, second := e.event(), e.event()
	if r.LabelCostNanoUSD != first.CostNanoUSD+second.CostNanoUSD || e.spent() != r.LabelCostNanoUSD {
		t.Errorf("cost = %d, events %d + %d, spent %d", r.LabelCostNanoUSD, first.CostNanoUSD, second.CostNanoUSD, e.spent())
	}

	e.d.status = http.StatusInternalServerError
	e.w.label(t.Context(), dataplane.LabelSample{OrgID: e.orgID, KeyID: e.keyID, Surface: "chat_completions", Body: []byte(chat("again"))})
	rows := e.labels()
	last := rows[len(rows)-1]
	if last.Status != store.LabelFailed || last.Difficulty != "" {
		t.Errorf("row = %+v", last)
	}
	// Calls that were not billed give their reservation back.
	if e.spent() != r.LabelCostNanoUSD {
		t.Errorf("spent = %d, want %d", e.spent(), r.LabelCostNanoUSD)
	}
}

// No text is stored or logged, also with request tracing on the pay key and a
// provider whose error repeats what it was sent.
func TestNoTextStoredOrLogged(t *testing.T) {
	e := newTestEnv(t)
	e.policy(e.payKeyID, `"tracing":true`)
	e.settings.KeyIDs = []string{e.keyID}
	e.reload()
	body := `{"model":"chat/m","messages":[{"role":"system","content":"` + canary + ` s"},{"role":"user","content":"` + canary + ` u1"},{"role":"assistant","content":"` + canary + ` a"},{"role":"user","content":"` + canary + ` u2"}]}`
	e.send(body)
	e.send(body)
	e.waitQueued(2)
	first := <-e.w.queue
	e.w.label(t.Context(), first)
	ok := e.event()
	e.d.set(func() { e.d.status, e.d.echo = http.StatusBadRequest, true })
	e.drain()
	bad := e.event()
	if n := len(e.d.calls()); n != 2 || !strings.Contains(e.d.calls()[0], canary) {
		t.Fatalf("calls = %d", n)
	}
	for _, ev := range []any{ok, bad} {
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(canary)) {
			t.Errorf("usage event holds text: %s", raw)
		}
	}
	if ok.Trace != nil || bad.Trace != nil {
		t.Error("the label call was captured for the request log")
	}
	if strings.Contains(e.logs.String(), canary) {
		t.Errorf("logged: %s", e.logs.String())
	}
	files, err := filepath.Glob(e.dbPath + "*")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f) //nolint:gosec // the test's own database
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(canary)) {
			t.Errorf("%s holds text", f)
		}
	}
	if len(e.labels()) != 2 {
		t.Errorf("rows = %d", len(e.labels()))
	}
}

func TestOfferNeverBlocks(t *testing.T) {
	w := New(Options{})
	small := dataplane.LabelSample{Body: []byte("x")}
	for range queueSize {
		if !w.Offer(small) {
			t.Fatal("dropped early")
		}
	}
	if w.Offer(small) || w.Offer(dataplane.LabelSample{Body: make([]byte, maxSample+1)}) {
		t.Error("offer over a bound succeeded")
	}
	w = New(Options{})
	big := dataplane.LabelSample{Body: make([]byte, maxSample)}
	n := 0
	for w.Offer(big) {
		n++
	}
	if dropped, _ := w.Counters(); n != maxQueued/maxSample || dropped != 1 {
		t.Errorf("queued %d, dropped %d", n, dropped)
	}
}

func TestAccuracy(t *testing.T) {
	e := newTestEnv(t)
	// The model calls everything code, and hard only when it says "prove".
	e.d.answer = func(input string) (string, string) {
		if strings.Contains(input, "prove") {
			return "hard", "code"
		}
		return "simple", "code"
	}
	got := e.w.Accuracy(t.Context(), e.settings, []Row{
		{Text: "fix this", Difficulty: "simple", Kind: "code"},
		{Text: "prove it", Difficulty: "hard", Kind: "reason"},
		{Text: "write a plan", Difficulty: "hard", Kind: "write"},
		{Text: "mail bob@example.com", Difficulty: "simple", Kind: "write"},
	})
	want := []Score{{"simple", 1, 1}, {"medium", 0, 0}, {"hard", 1, 2}}
	for i, s := range got.Difficulty {
		if s != want[i] {
			t.Errorf("difficulty %+v, want %+v", s, want[i])
		}
	}
	for _, s := range got.Kinds {
		total := map[string]int{"code": 1, "reason": 1, "write": 1}[s.Value]
		right := map[string]int{"code": 1}[s.Value]
		if s.Total != total || s.Right != right {
			t.Errorf("kind %+v", s)
		}
	}
	if got.Run != 4 || got.Private != 1 || got.Unanswered != 0 || got.StoppedEarly || got.CostNanoUSD == 0 || e.spent() != got.CostNanoUSD {
		t.Errorf("= %+v", got)
	}
	if len(e.d.calls()) != 3 || len(e.labels()) != 0 {
		t.Errorf("calls = %d, rows = %d", len(e.d.calls()), len(e.labels()))
	}
}

func TestAccuracyStopsInTime(t *testing.T) {
	e := newTestEnv(t)
	at := time.Now()
	var mu = make(chan struct{}, 1)
	mu <- struct{}{}
	// Every look at the clock is a second later than the last.
	e.w.now = func() time.Time { <-mu; defer func() { mu <- struct{}{} }(); at = at.Add(time.Second); return at }
	got := e.w.Accuracy(t.Context(), e.settings, BuiltinRows())
	if !got.StoppedEarly || got.Run == 0 || got.Run >= got.Rows {
		t.Errorf("= %+v", got)
	}
}

func TestBuiltinRowsAreSendable(t *testing.T) {
	a := ask.DefaultAnswers()
	if ask.CheckAnswers(a) != "" {
		t.Fatal(ask.CheckAnswers(a))
	}
	for _, r := range BuiltinRows() {
		if _, ok := ask.Typed(r.Text); !ok {
			t.Errorf("private: %s", r.Text)
		}
		if _, _, ok := ask.Read(choice(r.Difficulty), a.Difficulty); !ok {
			t.Errorf("difficulty %q", r.Difficulty)
		}
		if _, _, ok := ask.Read(choice(r.Kind), a.Kinds); !ok {
			t.Errorf("kind %q", r.Kind)
		}
	}
	if len(BuiltinRows()) < 35 {
		t.Error("too few rows")
	}
}

func TestPruneAfterNinetyDays(t *testing.T) {
	e := newTestEnv(t)
	now := time.Now()
	for _, age := range []time.Duration{89 * 24 * time.Hour, 91 * 24 * time.Hour} {
		if err := e.st.AddRequestLabel(context.Background(), store.RequestLabel{OrgID: e.orgID, KeyID: e.keyID, Status: store.LabelPrivate, CreatedAt: now.Add(-age)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.w.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := len(e.labels()); n != 1 {
		t.Errorf("left %d", n)
	}
}

func choice(v string) canonical.DecisionAnswer {
	raw, _ := json.Marshal(v)
	return canonical.DecisionAnswer{Type: canonical.DecisionChoice, Choice: raw}
}

// A full queue drops picks and counts them; Stop writes what waits; Prune
// removes the old ones.
func TestRoutePicksAreQueuedWrittenAndPruned(t *testing.T) {
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now()
	w := New(Options{Store: st, Now: func() time.Time { return now }})
	pick := dataplane.Pick{Time: now, OrgID: "org_1", ConfigID: "cfg_1", KeyID: "key_1", Reason: dataplane.SmartLabelled, Target: "small"}
	for range pickQueueSize {
		if !w.OfferPick(pick) {
			t.Fatal("dropped before the queue was full")
		}
	}
	if w.OfferPick(pick) || w.PicksDropped() != 1 {
		t.Errorf("dropped = %d", w.PicksDropped())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w.writePicks(ctx) // what Stop does
	list, err := st.ListRoutePicks(t.Context(), "org_1", "cfg_1", 2000)
	if err != nil || len(list) != pickQueueSize {
		t.Fatalf("%d written, %v", len(list), err)
	}
	now = now.Add(Retention + time.Second)
	if err := w.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListRoutePicks(t.Context(), "org_1", "", 10); len(list) != 0 {
		t.Errorf("%d left", len(list))
	}
}
