package security

import (
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// protect sets the mode, stores the usage added so far and runs auto-protect.
func (e *env) protect(mode string, noted ...store.KeyAddress) map[string]store.KeyProtection {
	e.t.Helper()
	ctx := e.t.Context()
	if err := e.st.SetProtectMode(ctx, mode); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.UpsertUsageRollups(ctx, e.rows); err != nil {
		e.t.Fatal(err)
	}
	e.rows = nil
	w := New(Options{Store: e.st, Snapshots: snapshots(e), Components: []Component{}, Now: func() time.Time { return now },
		Addresses: func() []store.KeyAddress { return noted }})
	if err := w.Protect(ctx); err != nil {
		e.t.Fatal(err)
	}
	states, err := e.st.ListKeyProtections(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]store.KeyProtection{}
	for _, s := range states {
		out[s.KeyID] = s
	}
	return out
}

func from(k store.VirtualKey, network string, at time.Time) store.KeyAddress {
	return store.KeyAddress{KeyID: k.ID, Address: network, FirstSeen: at, LastSeen: at}
}

func TestStolenKeyIsPausedAndNormalGrowthIsNot(t *testing.T) {
	e := newEnv(t)
	const month = 60 * day
	hour := now.Truncate(time.Hour)
	key := func(name string) store.VirtualKey {
		k := e.key(name, month)
		e.normal(k)
		return k
	}
	// Stolen: twenty times the volume, on a model it never used.
	model := key("stolen-model")
	e.use(model, hour, 200, "frontier", 3000)
	// Stolen: twenty times the volume from a network never seen.
	network := key("stolen-network")
	e.use(network, hour, 200, "small", 1200)
	// Growth: twice as busy as ever, and trying a new model.
	grown := key("grown")
	e.use(grown, hour, 200, "frontier", 120)
	// A batch job: very busy, but its usual model from its usual network.
	batch := key("batch")
	e.use(batch, hour, 200, "small", 3000)
	// A new model, at the usual volume.
	trying := key("trying")
	e.use(trying, hour, 200, "frontier", 40)
	// A young key has no normal.
	young := e.key("young", 2*day)
	e.use(young, hour, 200, "frontier", 3000)
	exempt := key("exempt")
	if err := e.st.SetKeyExempt(t.Context(), exempt.ID, true); err != nil {
		t.Fatal(err)
	}
	e.use(exempt, hour, 200, "frontier", 3000)

	old := now.Add(-10 * day)
	for _, k := range []store.VirtualKey{network, batch} {
		if err := e.st.SaveKeyAddresses(t.Context(), []store.KeyAddress{from(k, "203.0.113.0/24", old)}); err != nil {
			t.Fatal(err)
		}
	}
	got := e.protect(store.ProtectOn, from(network, "198.51.100.0/24", hour.Add(time.Minute)),
		from(batch, "203.0.113.0/24", hour.Add(time.Minute)))

	for name, k := range map[string]store.VirtualKey{"stolen-model": model, "stolen-network": network} {
		if got[k.ID].PausedAt.IsZero() {
			t.Errorf("%s was not paused", name)
		}
	}
	if r := got[model.ID].Reason; !strings.Contains(r, "openai/frontier") || !strings.Contains(r, "requests in one hour") && !strings.Contains(r, "spent") {
		t.Errorf("reason = %q", r)
	}
	if r := got[network.ID].Reason; !strings.Contains(r, "198.51.100.0/24") {
		t.Errorf("reason = %q", r)
	}
	for name, k := range map[string]store.VirtualKey{"grown": grown, "batch": batch, "trying": trying, "young": young, "exempt": exempt} {
		if !got[k.ID].PausedAt.IsZero() {
			t.Errorf("%s was paused: %s", name, got[k.ID].Reason)
		}
	}

	// Each pause is a finding and an audit event.
	findings, err := e.st.ListSecurityFindings(t.Context(), e.org, store.FindingOpen, 100)
	if err != nil {
		t.Fatal(err)
	}
	events, err := e.st.ListAuditEvents(t.Context(), store.AuditFilter{OrgID: e.org, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 2 || len(events) != 2 || events[0].Action != "key.auto_paused" {
		t.Errorf("findings %d, audit %+v", len(findings), events)
	}

	// A resumed key is not judged again on the same hour.
	if was, err := e.st.ResumeKey(t.Context(), model.ID, now.Add(ResumeQuiet)); err != nil || !was {
		t.Fatalf("resume = %v, %v", was, err)
	}
	if after := e.protect(store.ProtectOn); !after[model.ID].PausedAt.IsZero() {
		t.Error("paused again right after a resume")
	}
}

func TestRecordOnlyAndOffChangeNothing(t *testing.T) {
	e := newEnv(t)
	k := e.key("stolen", 60*day)
	e.normal(k)
	e.use(k, now.Truncate(time.Hour), 200, "frontier", 3000)
	if got := e.protect(store.ProtectOff); len(got) != 0 {
		t.Fatalf("off = %+v", got)
	}
	got := e.protect(store.ProtectRecord)
	if !got[k.ID].PausedAt.IsZero() || got[k.ID].WouldPauseAt.IsZero() || got[k.ID].Reason == "" {
		t.Fatalf("record = %+v", got[k.ID])
	}
	blocks, err := e.st.TrafficBlocks(t.Context())
	if err != nil || len(blocks.Paused) != 0 || blocks.Stopped {
		t.Errorf("blocks = %+v, %v", blocks, err)
	}
}
