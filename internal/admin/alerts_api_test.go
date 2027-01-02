package admin_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/requestlog"
	"github.com/zapway/zapway/internal/settings"
	"github.com/zapway/zapway/internal/store"
)

type channelView struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Host          string   `json:"host"`
	Server        bool     `json:"server"`
	SecretsSet    []string `json:"secrets_set"`
	SigningSecret string   `json:"signing_secret"`
	LastResult    *struct {
		Status string `json:"status"`
	} `json:"last_result"`
}

// hookServer answers 200, or 404 under /missing, and keeps the bodies.
func hookServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.HasPrefix(r.URL.Path, "/missing") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		got = append(got, string(b))
		mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

func loopback(t *testing.T) *netguard.Guard {
	t.Helper()
	g, err := netguard.New("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func withGuard(g *netguard.Guard) fxOpt { return func(d *admin.Deps, _ *fx) { d.Guard = g } }

func TestAlertChannelAPI(t *testing.T) {
	srv, received := hookServer(t)
	guard := loopback(t)
	f := newFx(t, withGuard(guard))
	// Another replica, started before the channel is saved.
	hub := alerts.NewHub(alerts.HubOptions{Store: f.st, Cipher: f.cipher, Guard: guard})

	const canary = "canaryPATH"
	var c channelView
	f.got(f.do("POST", apiBase+"/alert-channels", map[string]any{"type": "webhook", "name": "ops", "kinds": []string{"provider_down"},
		"url": srv.URL + "/" + canary}), 201).JSON(t, &c)
	if !strings.HasPrefix(c.SigningSecret, "whsec_") || c.Host != strings.TrimPrefix(srv.URL, "http://") ||
		strings.Join(c.SecretsSet, ",") != "signing_secret,url" {
		t.Fatalf("created = %+v", c)
	}
	if err := hub.Publish(t.Context(), alerts.Event{Key: "k", Kind: alerts.KindProviderDown, OrgID: f.orgID,
		Title: "down", Text: "it is down", Severity: alerts.SeverityCritical}); err != nil {
		t.Fatal(err)
	}
	if err := hub.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := received(); len(got) != 1 || !strings.Contains(got[0], "it is down") {
		t.Fatalf("received %v", got)
	}

	var test struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	f.got(f.do("POST", apiBase+"/alert-channels/"+c.ID+"/test", nil), 200).JSON(t, &test)
	if !test.OK || test.Error != "" {
		t.Fatalf("test = %+v", test)
	}
	f.got(f.do("PATCH", apiBase+"/alert-channels/"+c.ID, map[string]any{"url": srv.URL + "/missing/" + canary, "name": "renamed"}), 200)
	f.got(f.do("POST", apiBase+"/alert-channels/"+c.ID+"/test", nil), 200).JSON(t, &test)
	if test.OK || test.Error != "answered with status 404" {
		t.Fatalf("test = %+v", test)
	}

	// Nothing read back holds the path or a secret.
	var seen []string
	for _, path := range []string{"/alert-channels", "/alert-channels/" + c.ID, "/alert-history", "/audit"} {
		seen = append(seen, string(f.got(f.do("GET", apiBase+path, nil), 200).Body))
	}
	stored, err := f.st.GetAlertChannel(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen = append(seen, stored.Config, stored.Secret, f.logs.String())
	db, err := os.ReadFile(f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	wal, _ := os.ReadFile(f.dbPath + "-wal")
	seen = append(seen, string(db), string(wal))
	for i, s := range seen {
		for _, secret := range []string{canary, "whsec_", strings.TrimPrefix(c.SigningSecret, "whsec_")} {
			if strings.Contains(s, secret) {
				t.Errorf("output %d holds a secret", i)
			}
		}
	}

	var history struct {
		Data []struct {
			Status, Title, Kind string
		} `json:"data"`
		NextAfter *string `json:"next_after"`
	}
	f.got(f.do("GET", apiBase+"/alert-history?status=sent&kind=provider_down&channel_id="+c.ID, nil), 200).JSON(t, &history)
	if len(history.Data) != 1 || history.Data[0].Title != "down" || history.NextAfter != nil {
		t.Fatalf("history = %+v", history)
	}
	f.got(f.do("GET", apiBase+"/alert-history?status=lost", nil), 400)
	f.got(f.do("POST", apiBase+"/alert-channels", map[string]any{"type": "slack", "name": "n", "kinds": []string{"budget"},
		"url": "https://10.0.0.1/x"}), 400)
	f.got(f.do("POST", apiBase+"/alert-channels", map[string]any{"type": "slack", "name": "n", "kinds": []string{"budget"},
		"url": srv.URL, "team_ids": []string{"team_nobody"}}), 400)
	f.got(f.do("POST", apiBase+"/alert-channels", map[string]any{"type": "pagerduty", "name": "n", "kinds": []string{"skill_run"},
		"routing_key": "k"}), 400)
	f.got(f.do("DELETE", apiBase+"/alert-channels/"+c.ID, nil), 204)
	f.got(f.do("GET", apiBase+"/alert-channels/"+c.ID, nil), 404)
}

type namedSender string

func (n namedSender) Name() string                           { return string(n) }
func (namedSender) Send(context.Context, alerts.Alert) error { return nil }

func TestServerChannelsAreListedWithoutAddresses(t *testing.T) {
	f := newFx(t, func(d *admin.Deps, f *fx) {
		d.Alerts = alerts.NewHub(alerts.HubOptions{Store: f.st, Server: []alerts.Sender{namedSender("slack")}})
	})
	var list struct {
		Data []channelView `json:"data"`
	}
	f.got(f.do("GET", apiBase+"/alert-channels", nil), 200).JSON(t, &list)
	if len(list.Data) != 1 || !list.Data[0].Server || list.Data[0].Type != "slack" || list.Data[0].Host != "" {
		t.Fatalf("channels = %+v", list.Data)
	}
	f.got(f.do("DELETE", apiBase+"/alert-channels/env:slack", nil), 404)
}

func TestAlertChannelNeedsTheMasterKey(t *testing.T) {
	f := newFx(t, withoutCipher())
	r := f.got(f.do("POST", apiBase+"/alert-channels", map[string]any{"type": "slack", "name": "n", "kinds": []string{"budget"},
		"url": "https://hooks.example.com/x"}), 409)
	if r.errCode(t) != "master_key_not_configured" {
		t.Fatalf("code = %s", r.errCode(t))
	}
}

// wouldDelete is a request log with old rows.
type wouldDelete struct{ days int }

func (w wouldDelete) Preview(_ context.Context, d time.Duration) (requestlog.Removal, error) {
	if int(d/(24*time.Hour)) >= w.days {
		return requestlog.Removal{}, nil
	}
	return requestlog.Removal{Days: 2, Rows: 40, OldestKept: time.Date(2026, 5, 25, 0, 0, 0, 0, time.UTC)}, nil
}

type settingsView struct {
	SecurityChecks struct {
		Value  bool   `json:"value"`
		Source string `json:"source"`
	} `json:"security_checks"`
	ModelWatch struct {
		Value  bool   `json:"value"`
		Source string `json:"source"`
	} `json:"model_watch"`
	LogRetention struct {
		Days      int    `json:"days"`
		Source    string `json:"source"`
		Available bool   `json:"available"`
	} `json:"log_retention"`
	ServerOnly []admin.ServerSetting `json:"server_only"`
}

func TestSettingsAPI(t *testing.T) {
	f := newFx(t, func(d *admin.Deps, f *fx) {
		d.Settings = settings.New(f.st, map[string]string{settings.SecurityChecks: "on"}, nil)
		d.Retention, d.ModelWatch, d.Security = wouldDelete{days: 5}, true, fakeChecks{}
		d.ServerSettings = []admin.ServerSetting{{Name: "Master key", Env: "GW_MASTER_KEY", Set: true}}
	})
	var s settingsView
	f.got(f.do("GET", apiBase+"/settings", nil), 200).JSON(t, &s)
	if s.SecurityChecks.Source != "server" || s.ModelWatch.Source != "default" || !s.ModelWatch.Value ||
		s.LogRetention.Days != 7 || !s.LogRetention.Available || len(s.ServerOnly) != 1 {
		t.Fatalf("settings = %+v", s)
	}
	// A setting fixed on the server is not saved, and neither is the rest.
	f.got(f.do("PUT", apiBase+"/settings", map[string]any{"model_watch": false, "security_checks": false}), 409)
	enabled := func(path, field string) bool {
		var m map[string]any
		f.got(f.do("GET", apiBase+path, nil), 200).JSON(t, &m)
		v, ok := m[field].(bool)
		if !ok {
			t.Fatalf("%s has no %s: %v", path, field, m)
		}
		return v
	}
	if !enabled("/model-watch", "enabled") || !enabled("/security/findings", "checks_enabled") {
		t.Fatal("not enabled at the start")
	}
	f.got(f.do("PUT", apiBase+"/settings", map[string]any{"model_watch": false}), 200).JSON(t, &s)
	if s.ModelWatch.Value || s.ModelWatch.Source != "saved" || enabled("/model-watch", "enabled") {
		t.Fatalf("settings = %+v", s)
	}

	var preview struct {
		Days, Rows int
	}
	f.got(f.do("GET", apiBase+"/settings/log-retention/preview?days=3", nil), 200).JSON(t, &preview)
	if preview.Days != 2 || preview.Rows != 40 {
		t.Fatalf("preview = %+v", preview)
	}
	f.got(f.do("GET", apiBase+"/settings/log-retention/preview?days=0", nil), 400)
	r := f.got(f.do("PUT", apiBase+"/settings", map[string]any{"log_retention_days": 3}), 409)
	if r.errCode(t) != "confirm_required" {
		t.Fatalf("code = %s", r.errCode(t))
	}
	if _, err := f.st.GetSetting(t.Context(), settings.LogRetention); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("the retention was saved without confirmation")
	}
	f.got(f.do("PUT", apiBase+"/settings", map[string]any{"log_retention_days": 3, "confirm_delete": true}), 200).JSON(t, &s)
	if s.LogRetention.Days != 3 || s.LogRetention.Source != "saved" {
		t.Fatalf("settings = %+v", s)
	}
	// Longer deletes nothing, so needs no confirmation.
	f.got(f.do("PUT", apiBase+"/settings", map[string]any{"log_retention_days": 30}), 200)
	f.got(f.do("PUT", apiBase+"/settings", map[string]any{"log_retention_days": 400}), 400)
}

type fakeChecks struct{}

func (fakeChecks) LastScan() time.Time { return time.Time{} }
func (fakeChecks) ComponentCount() int { return 0 }

// got is must that returns the answer.
func (f *fx) got(r resp, code int) resp {
	f.t.Helper()
	f.must(r, code)
	return r
}
