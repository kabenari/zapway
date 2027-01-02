package postgres

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/postgres/pgtest"
)

type counter struct {
	mu  sync.Mutex
	got map[string]int
}

func (*counter) Name() string { return "webhook" }

func (c *counter) Send(_ context.Context, a alerts.Alert) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got[a.Text]++
	return nil
}

// Two replicas publishing and dispatching the same events send each one once.
func TestTwoAlertHubsSendEachEventOnce(t *testing.T) {
	dsn := pgtest.DSN(t)
	sent := &counter{got: map[string]int{}}
	var hubs []*alerts.Hub
	var org store.Org
	for range 2 {
		s := open(t, Options{DSN: dsn})
		if org.ID == "" {
			var err error
			if org, err = s.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"}); err != nil {
				t.Fatal(err)
			}
		}
		hubs = append(hubs, alerts.NewHub(alerts.HubOptions{Store: s, Server: []alerts.Sender{sent}}))
	}
	var wg sync.WaitGroup
	for _, h := range hubs {
		wg.Go(func() {
			for i := range 20 {
				err := h.Publish(t.Context(), alerts.Event{Key: fmt.Sprint(i), Kind: alerts.KindModelWatch, OrgID: org.ID,
					Title: "t", Text: fmt.Sprint(i), Severity: alerts.SeverityInfo, Lasting: i%2 == 0})
				if err != nil {
					t.Error(err)
				}
				if err := h.Dispatch(t.Context()); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if err := hubs[0].Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sent.got) != 20 {
		t.Fatalf("sent %d events, want 20: %v", len(sent.got), sent.got)
	}
	for text, n := range sent.got {
		if n != 1 {
			t.Errorf("event %s sent %d times", text, n)
		}
	}
}
