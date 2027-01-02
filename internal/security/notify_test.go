package security

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/store"
)

type fakeSender struct {
	fail bool
	got  []alerts.Alert
}

func (f *fakeSender) Name() string { return "fake" }

func (f *fakeSender) Send(_ context.Context, a alerts.Alert) error {
	if f.fail {
		return errors.New("down")
	}
	f.got = append(f.got, a)
	return nil
}

func TestOneFindingSendsOneAlert(t *testing.T) {
	e := newEnv(t)
	sender := &fakeSender{fail: true}
	w := New(Options{Store: e.st, Snapshots: snapshots(e), Components: []Component{}, Alerts: []alerts.Sender{sender},
		Now:       func() time.Time { return now },
		WrongKeys: func(min int) []WrongKeySource { return []WrongKeySource{{Address: "203.0.113.5", Count: min}} }})
	scan := func() {
		t.Helper()
		if err := w.Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	scan() // the channel is down: nothing is delivered and nothing is lost
	sender.fail = false
	scan()
	scan()
	if len(sender.got) != 1 || sender.got[0].Type != "security_finding" {
		t.Fatalf("alerts = %+v", sender.got)
	}
	found, err := e.st.ListSecurityFindings(t.Context(), e.org, store.FindingOpen, 10)
	if err != nil || len(found) != 1 || found[0].Kind != kindWrongKeys || found[0].AlertedAt.IsZero() {
		t.Fatalf("findings = %+v, %v", found, err)
	}
}
