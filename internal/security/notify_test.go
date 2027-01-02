package security

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

type fakePublisher struct {
	fail bool
	got  []alerts.Event
}

func (f *fakePublisher) Wants(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func (f *fakePublisher) Publish(_ context.Context, e alerts.Event) error {
	if f.fail {
		return errors.New("down")
	}
	f.got = append(f.got, e)
	return nil
}

func (f *fakePublisher) Seen(context.Context, string, string) error { return nil }

func wrongKeysFrom(min int) []WrongKeySource {
	return []WrongKeySource{{Address: "203.0.113.5", Count: min}}
}

func TestOneFindingSendsOneAlert(t *testing.T) {
	e := newEnv(t)
	pub := &fakePublisher{fail: true}
	w := New(Options{Store: e.st, Snapshots: snapshots(e), Components: []Component{}, Alerts: pub,
		Now: func() time.Time { return now }, WrongKeys: wrongKeysFrom})
	scan := func() {
		t.Helper()
		if err := w.Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	scan() // the event cannot be stored: nothing is lost
	pub.fail = false
	scan()
	scan()
	if len(pub.got) != 1 || pub.got[0].Kind != alerts.KindSecurity {
		t.Fatalf("alerts = %+v", pub.got)
	}
	found, err := e.st.ListSecurityFindings(t.Context(), e.org, store.FindingOpen, 10)
	if err != nil || len(found) != 1 || found[0].Kind != kindWrongKeys || found[0].AlertedAt.IsZero() {
		t.Fatalf("findings = %+v, %v", found, err)
	}
}

type serverSender struct{ got []alerts.Alert }

func (s *serverSender) Name() string { return "slack" }

func (s *serverSender) Send(_ context.Context, a alerts.Alert) error {
	s.got = append(s.got, a)
	return nil
}

// A finding reaches a channel added in the UI and the server's own, once each,
// also when the alert watch sees it too.
func TestFindingReachesUIAndServerChannels(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	var bodies []string
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, string(b))
	}))
	defer hook.Close()
	guard, err := netguard.New("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	key, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	server := &serverSender{}
	hub := alerts.NewHub(alerts.HubOptions{Store: e.st, Cipher: cipher, Guard: guard, Server: []alerts.Sender{server},
		Now: func() time.Time { return now }})
	name, url, kinds := "hook", secrets.NewSecret(hook.URL), []string{alerts.KindSecurity}
	c, _, err := hub.Apply(store.AlertChannel{ID: store.NewID(store.PrefixAlertChannel), OrgID: e.org, Type: alerts.TypeWebhook, Enabled: true},
		alerts.Change{Name: &name, URL: &url, Kinds: &kinds}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CreateAlertChannel(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	w := New(Options{Store: e.st, Snapshots: snapshots(e), Components: []Component{}, Alerts: hub,
		Now: func() time.Time { return now }, WrongKeys: wrongKeysFrom})
	watch := alerts.NewWatcher(alerts.WatcherOptions{Store: e.st, Hub: hub, Now: func() time.Time { return now }})
	for range 2 {
		if err := errors.Join(w.Scan(t.Context()), watch.Scan(t.Context()), hub.Dispatch(t.Context())); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 || !strings.Contains(bodies[0], "security_finding") || !strings.Contains(bodies[0], "203.0.113.5") {
		t.Fatalf("UI channel got %q", bodies)
	}
	if len(server.got) != 1 || !strings.Contains(server.got[0].Text, "203.0.113.5") {
		t.Fatalf("server channel got %+v", server.got)
	}
}
