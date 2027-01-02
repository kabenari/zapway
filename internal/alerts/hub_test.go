package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

// sink is a fake receiver of every HTTP channel type.
type sink struct {
	*httptest.Server
	mu     sync.Mutex
	got    map[string][]string // path to bodies
	header http.Header
	status map[string]int // path to answer
	hold   chan struct{}  // /slow waits for it
}

func newSink(t *testing.T) *sink {
	t.Helper()
	s := &sink{got: map[string][]string{}, status: map[string]int{}, hold: make(chan struct{})}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.HasPrefix(r.URL.Path, "/slow") {
			<-s.hold
		}
		s.mu.Lock()
		s.got[r.URL.Path] = append(s.got[r.URL.Path], string(b))
		s.header = r.Header.Clone()
		code := s.status[r.URL.Path]
		s.mu.Unlock()
		if code != 0 {
			w.WriteHeader(code)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *sink) bodies(path string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.got[path]...)
}

func (s *sink) answer(path string, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[path] = code
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type hubFix struct {
	t     *testing.T
	st    store.Store
	org   store.Org
	sink  *sink
	clock *clock
	o     HubOptions
	logs  *lockedBuffer
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func testCipher(t *testing.T) *secrets.Cipher {
	t.Helper()
	key, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	c, err := secrets.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newHubFix(t *testing.T) *hubFix {
	t.Helper()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &hubFix{t: t, st: st, sink: newSink(t), clock: &clock{t: now}, logs: &lockedBuffer{}}
	f.org = must(t)(st.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"}))
	f.o = HubOptions{Store: st, Cipher: testCipher(t), Guard: loopbackGuard(t), Now: f.clock.now,
		Logger: slog.New(slog.NewTextHandler(f.logs, nil))}
	return f
}

func sec(s string) *secrets.Secret {
	v := secrets.NewSecret(s)
	return &v
}

func ptr[T any](v T) *T { return &v }

// channel saves a channel the way the admin API does.
func (f *hubFix) channel(h *Hub, typ, name string, ch Change) store.AlertChannel {
	f.t.Helper()
	ch.Name = &name
	if ch.Kinds == nil {
		ch.Kinds = &[]string{KindProviderDown}
	}
	c, _, err := h.Apply(store.AlertChannel{ID: store.NewID(store.PrefixAlertChannel), OrgID: f.org.ID, Type: typ, Enabled: true}, ch, false)
	if err != nil {
		f.t.Fatalf("Apply %s: %v", name, err)
	}
	c, err = f.st.CreateAlertChannel(f.t.Context(), c)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

// hook is a webhook-type channel posting to a path of the sink.
func (f *hubFix) hook(h *Hub, path string, ch Change) store.AlertChannel {
	f.t.Helper()
	ch.URL = sec(f.sink.URL + path)
	return f.channel(h, TypeWebhook, path, ch)
}

func (f *hubFix) publish(h *Hub, e Event) {
	f.t.Helper()
	if e.OrgID == "" {
		e.OrgID = f.org.ID
	}
	if e.Kind == "" {
		e.Kind = KindProviderDown
	}
	if e.Title == "" {
		e.Title, e.Text = "provider openai down", "Provider openai is down."
	}
	if e.Severity == "" {
		e.Severity = SeverityCritical
	}
	if err := h.Publish(f.t.Context(), e); err != nil {
		f.t.Fatal(err)
	}
}

func dispatch(t *testing.T, h *Hub) {
	t.Helper()
	if err := h.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (f *hubFix) history() []store.AlertRecord {
	f.t.Helper()
	got, err := f.st.ListAlertHistory(f.t.Context(), store.AlertFilter{OrgID: f.org.ID})
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func (f *hubFix) count(path string, want int) {
	f.t.Helper()
	if got := f.sink.bodies(path); len(got) != want {
		f.t.Fatalf("%s got %d messages, want %d: %v", path, len(got), want, got)
	}
}

func TestChannelSavedLaterGetsTheNextAlert(t *testing.T) {
	f := newHubFix(t)
	a, b := NewHub(f.o), NewHub(f.o)
	a.Start(t.Context())
	defer a.Stop()
	f.hook(b, "/late", Change{})
	f.publish(b, Event{Key: "k1"})
	// Either replica may deliver it; b does, without being started.
	dispatch(t, b)
	a.Stop()
	f.count("/late", 1)
}

func TestTwoHubsSendEachEventOnce(t *testing.T) {
	f := newHubFix(t)
	a, b := NewHub(f.o), NewHub(f.o)
	f.hook(a, "/one", Change{})
	f.hook(a, "/two", Change{})
	var wg sync.WaitGroup
	for _, h := range []*Hub{a, b} {
		wg.Go(func() {
			for i := range 10 {
				e := Event{Key: fmt.Sprint("once", i), Kind: KindProviderDown, OrgID: f.org.ID, Title: "t", Text: "x", Severity: SeverityInfo}
				for _, lasting := range []bool{false, true} {
					e.Lasting, e.Key = lasting, fmt.Sprint(lasting, i)
					if err := h.Publish(t.Context(), e); err != nil {
						t.Error(err)
					}
				}
				if err := h.Dispatch(t.Context()); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	dispatch(t, a)
	f.count("/one", 20)
	f.count("/two", 20)
}

func TestClaimedDeliveryIsLeftUntilTheLeaseEnds(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	c := f.hook(h, "/one", Change{})
	f.publish(h, Event{Key: "k"})
	due, err := f.st.DueAlertDeliveries(t.Context(), c.ID, f.clock.now(), 10)
	if err != nil || len(due) != 1 {
		t.Fatalf("due = %v, %v", due, err)
	}
	// Another replica claimed it and died.
	if ok, err := f.st.ClaimAlertDelivery(t.Context(), due[0].ID, f.clock.now(), f.clock.now().Add(lease)); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	f.clock.add(lease - time.Second)
	dispatch(t, h)
	f.count("/one", 0)
	f.clock.add(time.Second)
	dispatch(t, h)
	f.count("/one", 1)
}

func TestFailingChannelIsRetriedAlone(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	f.hook(h, "/ok", Change{})
	f.hook(h, "/bad", Change{})
	f.sink.answer("/bad", http.StatusInternalServerError)
	f.publish(h, Event{Key: "k"})
	dispatch(t, h)
	f.count("/ok", 1)
	f.count("/bad", 1)
	for i, wait := range []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, time.Hour} {
		f.clock.add(wait - time.Second)
		dispatch(t, h)
		f.count("/bad", i+1)
		f.clock.add(time.Second)
		dispatch(t, h)
		f.count("/bad", i+2)
	}
	for _, r := range f.history() {
		if r.ChannelName == "/bad" && (r.Status != store.DeliveryPending || r.Error != "answered with status 500" || r.Attempts != 7 || !r.NextAt.Equal(f.clock.now().Add(time.Hour))) {
			t.Fatalf("history = %+v", r)
		}
	}
	f.sink.answer("/bad", 0)
	f.clock.add(time.Hour)
	dispatch(t, h)
	f.clock.add(48 * time.Hour)
	dispatch(t, h)
	f.count("/bad", 8)
	f.count("/ok", 1)
}

func TestGivesUpAfterADay(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	f.hook(h, "/bad", Change{})
	f.sink.answer("/bad", http.StatusBadGateway)
	f.publish(h, Event{Key: "k"})
	for range 40 {
		dispatch(t, h)
		f.clock.add(time.Hour)
	}
	got := f.history()
	if len(got) != 1 || got[0].Status != store.DeliveryFailed || got[0].Error != "answered with status 502" {
		t.Fatalf("history = %+v", got)
	}
	if n := len(f.sink.bodies("/bad")); n < 20 || n > 30 {
		t.Fatalf("tried %d times", n)
	}
}

func TestSlowChannelDoesNotDelayOthers(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	f.hook(h, "/slow", Change{})
	f.hook(h, "/fast", Change{})
	h.Start(t.Context())
	defer h.Stop()
	defer close(f.sink.hold)
	arrived := func(n int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for len(f.sink.bodies("/fast")) < n {
			select {
			case <-tick.C:
			case <-ctx.Done():
				t.Fatalf("the fast channel waited for the slow one")
			}
		}
	}
	f.publish(h, Event{Key: "one"})
	arrived(1)
	f.publish(h, Event{Key: "two"})
	arrived(2)
	f.count("/slow", 0)
}

func TestRemovedAndPausedChannels(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	gone := f.hook(h, "/gone", Change{})
	paused := f.hook(h, "/paused", Change{})
	f.publish(h, Event{Key: "k"})
	if err := f.st.DeleteAlertChannel(t.Context(), gone.ID); err != nil {
		t.Fatal(err)
	}
	paused.Enabled = false
	if _, err := f.st.UpdateAlertChannel(t.Context(), paused); err != nil {
		t.Fatal(err)
	}
	dispatch(t, h)
	got := map[string]string{}
	for _, r := range f.history() {
		got[r.ChannelName] = r.Status + " " + r.Error
	}
	if got["/gone"] != "failed the channel was removed" || got["/paused"] != "failed the channel is paused" {
		t.Fatalf("history = %v", got)
	}
	f.count("/gone", 0)
	f.count("/paused", 0)
}

func TestTeamRouting(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	f.hook(h, "/all", Change{})
	f.hook(h, "/core", Change{TeamIDs: &[]string{"team_core"}})
	paused := f.hook(h, "/data", Change{TeamIDs: &[]string{"team_data"}, Enabled: ptr(false)})
	f.publish(h, Event{Key: "core", TeamID: "team_core"})
	f.publish(h, Event{Key: "other", TeamID: "team_other"})
	f.publish(h, Event{Key: "none"})
	// The paused channel counts as chosen: nothing goes elsewhere.
	f.publish(h, Event{Key: "data", TeamID: "team_data"})
	dispatch(t, h)
	f.count("/all", 2)
	f.count("/core", 1)
	f.count(paused.Name, 0)
	for team, want := range map[string]bool{"team_data": false, "team_core": true, "": true} {
		got, err := h.Wants(t.Context(), f.org.ID, team, KindProviderDown)
		if err != nil || got != want {
			t.Fatalf("Wants(%q) = %v, %v", team, got, err)
		}
	}
	if got, err := h.Wants(t.Context(), f.org.ID, "", KindErrorRate); err != nil || got {
		t.Fatalf("Wants a kind nobody chose = %v, %v", got, err)
	}
}

func TestLastingProblemOpensAndResolvesOnce(t *testing.T) {
	f := newHubFix(t)
	var posts []map[string]any
	var mu sync.Mutex
	pd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		posts = append(posts, m)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer pd.Close()
	f.o.PagerDutyURL = pd.URL
	h := NewHub(f.o)
	f.channel(h, TypePagerDuty, "pager", Change{RoutingKey: sec("rk")})
	f.channel(h, TypeSlack, "slack", Change{URL: sec(f.sink.URL + "/slack")})
	e := Event{Key: "provider:openai", Lasting: true}
	f.publish(h, e)
	f.publish(h, e)
	dispatch(t, h)
	// Seen again two minutes on: still the one problem.
	f.clock.add(2 * time.Minute)
	f.publish(h, e)
	f.clock.add(2 * time.Minute)
	sweep := func(h *Hub) {
		t.Helper()
		if err := h.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		dispatch(t, h)
	}
	sweep(h)
	if len(posts) != 1 {
		t.Fatalf("posts = %v", posts)
	}
	f.clock.add(time.Minute)
	// A restarted replica has not watched long enough to call it over.
	restarted := NewHub(f.o)
	sweep(restarted)
	f.count("/slack", 1)
	sweep(h)
	sweep(h)
	sweep(restarted)
	if len(posts) != 2 || posts[0]["event_action"] != "trigger" || posts[1]["event_action"] != "resolve" ||
		posts[0]["dedup_key"] != posts[1]["dedup_key"] || posts[0]["dedup_key"] == "" || posts[0]["routing_key"] != "rk" {
		t.Fatalf("posts = %v", posts)
	}
	f.count("/slack", 2)
	if got := f.sink.bodies("/slack")[1]; !strings.Contains(got, "recovered") {
		t.Fatalf("slack end = %s", got)
	}
	f.publish(h, e)
	dispatch(t, h)
	if len(posts) != 3 || posts[2]["event_action"] != "trigger" || posts[2]["dedup_key"] == posts[0]["dedup_key"] {
		t.Fatalf("reopened = %v", posts)
	}
	// Resolve ends it at once.
	if err := h.Resolve(t.Context(), f.org.ID, e.Key); err != nil {
		t.Fatal(err)
	}
	dispatch(t, h)
	if len(posts) != 4 || posts[3]["dedup_key"] != posts[2]["dedup_key"] {
		t.Fatalf("resolved = %v", posts)
	}
}

func TestEndIsToldOnlyAfterTheStart(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	f.channel(h, TypeSlack, "slack", Change{URL: sec(f.sink.URL + "/slack")})
	f.sink.answer("/slack", http.StatusInternalServerError)
	f.publish(h, Event{Key: "k", Lasting: true})
	dispatch(t, h)
	if err := h.Resolve(t.Context(), f.org.ID, "k"); err != nil {
		t.Fatal(err)
	}
	dispatch(t, h)
	f.count("/slack", 1)
	f.sink.answer("/slack", 0)
	f.clock.add(10 * time.Second)
	dispatch(t, h)
	dispatch(t, h)
	got := f.sink.bodies("/slack")
	if len(got) != 3 || strings.Contains(got[1], "recovered") || !strings.Contains(got[2], "recovered") {
		t.Fatalf("slack = %v", got)
	}
}

func TestInactiveProducerResolvesNothing(t *testing.T) {
	f := newHubFix(t)
	f.o.Active = func(_ context.Context, kind string) bool { return kind != KindModelWatch }
	h := NewHub(f.o)
	f.hook(h, "/one", Change{Kinds: &[]string{KindModelWatch}})
	f.publish(h, Event{Key: "k", Kind: KindModelWatch, Lasting: true})
	f.clock.add(time.Hour)
	if err := h.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if open, err := f.st.ListOpenAlertEvents(t.Context()); err != nil || len(open) != 1 {
		t.Fatalf("open = %v, %v", open, err)
	}
}

func TestWebhookBodyIsSigned(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	name := "hook"
	c, secret, err := h.Apply(store.AlertChannel{ID: "alch_1", OrgID: f.org.ID, Type: TypeWebhook, Enabled: true},
		Change{Name: &name, Kinds: &[]string{KindBenchmark}, URL: sec(f.sink.URL + "/signed")}, false)
	if err != nil || !strings.HasPrefix(secret, "whsec_") {
		t.Fatalf("Apply = %q, %v", secret, err)
	}
	if _, err := f.st.CreateAlertChannel(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	f.sink.answer("/signed", http.StatusInternalServerError)
	f.publish(h, Event{Key: "b1", Kind: KindBenchmark, TeamID: "", Severity: SeverityInfo, Body: map[string]any{"benchmark_id": "bm_1"}})
	dispatch(t, h)
	first := f.sink.header.Get("webhook-id")
	f.sink.answer("/signed", 0)
	f.clock.add(10 * time.Second)
	dispatch(t, h)
	body := f.sink.bodies("/signed")[1]
	id, ts := f.sink.header.Get("webhook-id"), f.sink.header.Get("webhook-timestamp")
	if id == "" || id != first || ts != fmt.Sprint(f.clock.now().Unix()) {
		t.Fatalf("headers id %q then %q, timestamp %q", first, id, ts)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + ts + "." + body))
	if want := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)); f.sink.header.Get("webhook-signature") != want {
		t.Fatalf("signature = %q, want %q", f.sink.header.Get("webhook-signature"), want)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "type", "status", "title", "text", "severity", "org_id", "team_id", "created_at", "data"} {
		if _, ok := m[k]; !ok {
			t.Errorf("body has no %s: %s", k, body)
		}
	}
	if m["type"] != KindBenchmark || m["status"] != "fired" || len(m) != 10 {
		t.Fatalf("body = %s", body)
	}
}

func TestSlackAndTeamsBodies(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	f.channel(h, TypeSlack, "s", Change{URL: sec(f.sink.URL + "/slack")})
	f.channel(h, TypeTeams, "t", Change{URL: sec(f.sink.URL + "/teams")})
	f.publish(h, Event{Key: "k", Title: "down", Text: "<!channel> [x](http://evil) is down"})
	dispatch(t, h)
	var slack map[string]string
	if err := json.Unmarshal([]byte(f.sink.bodies("/slack")[0]), &slack); err != nil || slack["text"] != "&lt;!channel&gt; [x](http://evil) is down" {
		t.Fatalf("slack = %v, %v", slack, err)
	}
	card := f.sink.bodies("/teams")[0]
	for _, want := range []string{`"type":"message"`, `"application/vnd.microsoft.card.adaptive"`, `"TextRun"`, `[x](http://evil) is down`} {
		if !strings.Contains(card, want) {
			t.Fatalf("teams card lacks %s: %s", want, card)
		}
	}
}

func TestTestGivesTheRealAnswer(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	ok := f.hook(h, "/ok", Change{})
	missing := f.hook(h, "/missing", Change{})
	f.sink.answer("/missing", http.StatusNotFound)
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	refused := f.channel(h, TypeSlack, "refused", Change{URL: sec("http://" + addr + "/x")})
	for want, c := range map[string]store.AlertChannel{"": ok, "answered with status 404": missing, "could not connect": refused} {
		err := h.Test(t.Context(), c)
		if (err == nil) != (want == "") || (err != nil && err.Error() != want) {
			t.Errorf("%s: Test = %v, want %q", c.Name, err, want)
		}
	}
	// The host is no longer allowed by the server.
	o := f.o
	o.Guard = &netguard.Guard{}
	if err := NewHub(o).Test(t.Context(), ok); err == nil || err.Error() != "address not allowed" {
		t.Errorf("Test without the allowed host = %v", err)
	}
}

func TestPrivateAddressesAreRefused(t *testing.T) {
	f := newHubFix(t)
	strict := &netguard.Guard{Resolver: fakeDNS(t, map[string]string{"hooks.example.com": "127.0.0.1"})}
	o := f.o
	o.Guard = strict
	h := NewHub(o)
	apply := func(typ string, ch Change) error {
		ch.Name, ch.Kinds = ptr("n"), &[]string{KindProviderDown}
		_, _, err := h.Apply(store.AlertChannel{ID: "alch_1", OrgID: f.org.ID, Type: typ}, ch, false)
		return err
	}
	for name, err := range map[string]error{
		"private url":  apply(TypeSlack, Change{URL: sec("https://10.0.0.1/x")}),
		"localhost":    apply(TypeWebhook, Change{URL: sec("https://localhost/x")}),
		"plain http":   apply(TypeTeams, Change{URL: sec("http://hooks.example.com/x")}),
		"user in url":  apply(TypeSlack, Change{URL: sec("https://u:p@hooks.example.com/x")}),
		"private smtp": apply(TypeEmail, Change{Address: ptr("192.168.0.1:25"), From: ptr("a@b.co"), To: &[]string{"c@d.co"}}),
	} {
		var bad *InputError
		if !errors.As(err, &bad) {
			t.Errorf("%s: %v, want it refused", name, err)
		}
	}
	// A name that only resolves to loopback passes the save and fails the send.
	c := f.channel(h, TypeSlack, "rebound", Change{URL: sec("https://hooks.example.com/x")})
	if err := h.Test(t.Context(), c); err == nil || err.Error() != "address not allowed" {
		t.Fatalf("Test = %v", err)
	}
}

func TestSecretsAreNotReusedForANewPlace(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	mail := f.channel(h, TypeEmail, "mail", Change{Address: ptr("smtp.example.com:587"), Username: ptr("u"),
		Password: sec("pw"), From: ptr("a@b.co"), To: &[]string{"c@d.co"}})
	pager := f.channel(h, TypePagerDuty, "pager", Change{RoutingKey: sec("rk")})
	hook := f.hook(h, "/h", Change{})
	refused := func(c store.AlertChannel, ch Change) {
		t.Helper()
		var bad *InputError
		if _, _, err := h.Apply(c, ch, false); !errors.As(err, &bad) {
			t.Fatalf("Apply = %v, want it refused", err)
		}
	}
	refused(mail, Change{Address: ptr("smtp.attacker.example:587")})
	refused(pager, Change{Region: ptr("eu")})
	if _, _, err := h.Apply(mail, Change{Address: ptr("smtp.other.example:587"), Password: sec("pw2")}, false); err != nil {
		t.Fatal(err)
	}
	if _, secret, err := h.Apply(mail, Change{Name: ptr("renamed")}, false); err != nil || secret != "" {
		t.Fatalf("rename = %q, %v", secret, err)
	}
	// The same host keeps the signing secret; a new host gets a new one.
	if _, secret, err := h.Apply(hook, Change{URL: sec(f.sink.URL + "/other")}, false); err != nil || secret != "" {
		t.Fatalf("same host = %q, %v", secret, err)
	}
	if _, secret, err := h.Apply(hook, Change{URL: sec("https://new.example.com/h")}, false); err != nil || secret == "" {
		t.Fatalf("new host = %q, %v", secret, err)
	}
	if _, secret, err := h.Apply(hook, Change{}, true); err != nil || secret == "" {
		t.Fatalf("rotate = %q, %v", secret, err)
	}
}

func TestNoSecretReachesTheStoreOrTheLog(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	const canary = "canarySECRET"
	f.sink.answer("/"+canary, http.StatusForbidden)
	c := f.channel(h, TypeSlack, "s", Change{URL: sec(f.sink.URL + "/" + canary)})
	p := f.channel(h, TypePagerDuty, "p", Change{RoutingKey: sec(canary)})
	f.o.PagerDutyURL = f.sink.URL + "/" + canary
	h = NewHub(f.o)
	f.publish(h, Event{Key: "k"})
	dispatch(t, h)
	var seen []string
	for _, r := range f.history() {
		seen = append(seen, r.Error)
	}
	for _, ch := range []store.AlertChannel{c, p} {
		seen = append(seen, ch.Config, ch.Secret, fmt.Sprint(h.Test(t.Context(), ch)))
	}
	seen = append(seen, f.logs.String())
	if strings.Contains(strings.Join(seen, "\n"), canary) {
		t.Fatalf("a secret leaked: %v", seen)
	}
}

func TestEmailChannel(t *testing.T) {
	f := newHubFix(t)
	h := NewHub(f.o)
	addr, got := fakeSMTP(t)
	c := f.channel(h, TypeEmail, "mail", Change{Address: ptr(addr), From: ptr("gw@example.test"), To: &[]string{"a@example.test"}})
	if err := h.Test(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	log := <-got
	for _, want := range []string{"RCPT TO:<a@example.test>", "Subject: zapway: test message", "Test message from zapway"} {
		if !strings.Contains(log, want) {
			t.Errorf("session lacks %q:\n%s", want, log)
		}
	}
	// The password is not sent to a server without TLS.
	addr, _ = fakeSMTP(t)
	c = f.channel(h, TypeEmail, "auth", Change{Address: ptr(addr), Username: ptr("u"), Password: sec("pw"),
		From: ptr("gw@example.test"), To: &[]string{"a@example.test"}})
	if err := h.Test(t.Context(), c); err == nil || err.Error() != errNoTLS.Error() {
		t.Fatalf("Test = %v", err)
	}
}

// With only GW_ALERT_* set, what is sent is what was sent before the hub.
func TestServerChannelsGetTheSameBytes(t *testing.T) {
	f := newHubFix(t)
	server, err := FromEnv(env(EnvWebhookURL, f.sink.URL+"/hook", EnvSlackURL, f.sink.URL+"/slack"), f.o.Guard)
	if err != nil {
		t.Fatal(err)
	}
	f.o.Server = server
	h := NewHub(f.o)
	reset := f.clock.now()
	budget := Alert{Type: "budget_alert", Text: "a <b> & c", Threshold: 80, Scope: "key", ScopeID: "k", Name: "ci",
		OrgID: f.org.ID, Period: "daily", LimitUSD: 10, SpentUSD: 8.1, ResetAt: &reset}
	f.publish(h, Event{Key: "b", Kind: KindBudget, Title: "t", Text: budget.Text, Body: budget, Lasting: true})
	skill := map[string]any{"type": "skill_run", "text": "ran <x>", "run_id": "r", "org_id": f.org.ID}
	f.publish(h, Event{Key: "s", Kind: KindSkillRun, Title: "t", Text: "ran <x>", Body: skill})
	// No other kind goes to them.
	f.publish(h, Event{Key: "p", Kind: KindProviderDown})
	dispatch(t, h)
	want := map[string][]any{"/hook": {budget, skill},
		"/slack": {map[string]string{"text": "a &lt;b&gt; &amp; c"}, map[string]string{"text": "ran &lt;x&gt;"}}}
	for path, bodies := range want {
		got := f.sink.bodies(path)
		if len(got) != len(bodies) {
			t.Fatalf("%s got %v", path, got)
		}
		for _, b := range bodies {
			raw, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(got, string(raw)) {
				t.Errorf("%s lacks %s in %v", path, raw, got)
			}
		}
	}
}
