package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

// publishRecorder collects OnPublish calls on a channel.
func publishRecorder() (func(*Snapshot), chan *Snapshot) {
	ch := make(chan *Snapshot, 64)
	return func(s *Snapshot) { ch <- s }, ch
}

// startManager starts a Manager over src and stops it at test end.
func startManager(t *testing.T, src Source, opts Options) (*Manager, chan *Snapshot) {
	t.Helper()
	onPub, pubs := publishRecorder()
	opts.OnPublish = onPub
	m := NewManager(src, nil, opts)
	if err := m.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(m.Stop)
	return m, pubs
}

func TestHolderEmptyBeforeFirstBuild(t *testing.T) {
	s := NewHolder().Current()
	if s == nil {
		t.Fatal("Current() = nil")
	}
	if s.Version() != 0 {
		t.Errorf("Version() = %d, want 0", s.Version())
	}
	if _, ok := s.Key("x"); ok {
		t.Error("Key found on empty snapshot")
	}
	if _, ok := s.Org("x"); ok {
		t.Error("Org found")
	}
	if _, ok := s.Team("x"); ok {
		t.Error("Team found")
	}
	if _, ok := s.Provider("o", "p"); ok {
		t.Error("Provider found")
	}
	if _, ok := s.ProviderByID("p"); ok {
		t.Error("ProviderByID found")
	}
	if _, _, ok := s.Model("o", "p/m"); ok {
		t.Error("Model found")
	}
	if _, ok := s.Alias("o", "a"); ok {
		t.Error("Alias found")
	}
	if _, ok := s.Config("c"); ok {
		t.Error("Config found")
	}
	if _, ok := s.Policy(store.ScopeOrg, "o"); ok {
		t.Error("Policy found")
	}
	if got := s.Budgets(store.ScopeOrg, "o"); len(got) != 0 {
		t.Errorf("Budgets = %v, want none", got)
	}
	if (s.Stats() != Stats{}) || len(s.Issues()) != 0 {
		t.Errorf("stats/issues not empty: %+v %v", s.Stats(), s.Issues())
	}
}

func TestHolderConcurrentCurrentAndPublish(t *testing.T) {
	h := NewHolder()
	const versions = 300
	snaps := make([]*Snapshot, versions+1)
	for v := 1; v <= versions; v++ {
		d := baseData()
		d.keys = []store.VirtualKey{{ID: fmt.Sprintf("key_%d", v), OrgID: "org_1", KeyHash: "h", KeyPrefix: "gw-aaaaaa"}}
		snaps[v] = mustBuildVersion(t, newFakeSource(d), uint64(v))
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			var last uint64
			for {
				select {
				case <-stop:
					return
				default:
				}
				s := h.Current()
				v := s.Version()
				if v < last {
					t.Errorf("version went backwards: %d after %d", v, last)
					return
				}
				last = v
				if v > 0 {
					k, ok := s.Key("h")
					if !ok || k.ID != fmt.Sprintf("key_%d", v) {
						t.Errorf("torn snapshot at version %d: key=%v ok=%v", v, k, ok)
						return
					}
				}
			}
		})
	}
	for v := 1; v <= versions; v++ {
		h.publish(snaps[v])
	}
	close(stop)
	wg.Wait()
	if got := h.Current().Version(); got != versions {
		t.Errorf("final version = %d, want %d", got, versions)
	}
}

func mustBuildVersion(t *testing.T, src Reader, v uint64) *Snapshot {
	t.Helper()
	s, err := Build(t.Context(), src, nil, v, buildNow)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return s
}

func TestManagerStartBuildsAndPublishes(t *testing.T) {
	src := newFakeSource(baseData())
	m, pubs := startManager(t, src, Options{Now: func() time.Time { return buildNow }})

	if got := m.Holder().Current().Version(); got != 1 {
		t.Fatalf("Version() = %d, want 1", got)
	}
	if got := len(pubs); got != 1 {
		t.Errorf("OnPublish calls = %d, want 1", got)
	}
	if src.callCount("Changes") != 1 {
		t.Errorf("Changes calls = %d, want 1", src.callCount("Changes"))
	}
	st := m.Status()
	if st.Version != 1 || !st.BuiltAt.Equal(buildNow) || st.Failures != 0 || st.LastError != nil {
		t.Errorf("Status = %+v", st)
	}
}

func TestManagerStartFailureLeavesHolderEmpty(t *testing.T) {
	src := newFakeSource(baseData())
	src.setErr("ListPolicies", errBoom)
	m := NewManager(src, nil, Options{})
	err := m.Start(t.Context())
	if err == nil {
		t.Fatal("Start succeeded, want error")
	}
	if !strings.Contains(err.Error(), "list policies") || !errors.Is(err, errBoom) {
		t.Errorf("error = %v, want wrapped list policies error", err)
	}
	if got := m.Holder().Current().Version(); got != 0 {
		t.Errorf("Version() = %d, want 0", got)
	}
	m.Stop() // no goroutine to wait for; must return immediately

	// A failed Start may be retried once the source recovers.
	src.setErr("ListPolicies", nil)
	if err := m.Start(t.Context()); err != nil {
		t.Fatalf("second Start: %v", err)
	}
	m.Stop()
}

func TestManagerStartTwiceFails(t *testing.T) {
	m, _ := startManager(t, newFakeSource(baseData()), Options{})
	if err := m.Start(t.Context()); err == nil {
		t.Fatal("second Start succeeded, want error")
	}
}

func TestManagerRebuildsOnChange(t *testing.T) {
	src := newFakeSource(baseData())
	m, pubs := startManager(t, src, Options{})
	<-pubs // version 1

	src.update(func(d *fakeData) {
		d.keys = append(d.keys, store.VirtualKey{ID: "key_new", OrgID: "org_1", KeyHash: "hashnew", KeyPrefix: "gw-dddddd"})
	})
	src.signal()

	s := waitFor(t, pubs, "version 2")
	if s.Version() != 2 {
		t.Fatalf("Version() = %d, want 2", s.Version())
	}
	if _, ok := s.Key("hashnew"); !ok {
		t.Error("new key missing from rebuilt snapshot")
	}
	if m.Holder().Current() != s {
		t.Error("holder does not hold the published snapshot")
	}
}

func TestManagerWriteDuringInitialBuildIsNotLost(t *testing.T) {
	src := newFakeSource(baseData())
	inBuild := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var gated atomic.Bool
	gated.Store(true)
	src.setHook(func(ctx context.Context, method string) {
		if method != "ListOrgs" || !gated.Load() {
			return
		}
		once.Do(func() {
			close(inBuild)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	})

	onPub, pubs := publishRecorder()
	m := NewManager(src, nil, Options{OnPublish: onPub})
	startErr := make(chan error, 1)
	go func() { startErr <- m.Start(t.Context()) }()
	t.Cleanup(m.Stop)

	<-inBuild
	// The subscription must already exist: a write now has to leave a signal.
	src.update(func(d *fakeData) {
		d.keys = append(d.keys, store.VirtualKey{ID: "key_late", OrgID: "org_1", KeyHash: "hashlate", KeyPrefix: "gw-eeeeee"})
	})
	src.signal()
	close(release)

	if err := waitFor(t, startErr, "Start"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	first := waitFor(t, pubs, "version 1")
	if first.Version() != 1 {
		t.Fatalf("first version = %d", first.Version())
	}
	second := waitFor(t, pubs, "version 2")
	if _, ok := second.Key("hashlate"); !ok {
		t.Error("write during initial build was lost")
	}
}

func TestManagerCoalescesBurstOfSignals(t *testing.T) {
	src := newFakeSource(baseData())
	m, pubs := startManager(t, src, Options{})
	<-pubs // version 1

	inBuild := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	src.setHook(func(ctx context.Context, method string) {
		if method != "ListOrgs" {
			return
		}
		once.Do(func() {
			close(inBuild)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	})

	src.signal()
	<-inBuild // build 2 is now gated
	for i := range 50 {
		src.update(func(d *fakeData) {
			d.keys = []store.VirtualKey{{ID: fmt.Sprintf("key_%d", i), OrgID: "org_1", KeyHash: "h", KeyPrefix: "gw-ffffff"}}
		})
		src.signal()
	}
	close(release)

	v2 := waitFor(t, pubs, "version 2")
	v3 := waitFor(t, pubs, "version 3")
	if v2.Version() != 2 || v3.Version() != 3 {
		t.Fatalf("versions = %d, %d; want 2, 3", v2.Version(), v3.Version())
	}
	if k, ok := v3.Key("h"); !ok || k.ID != "key_49" {
		t.Errorf("final snapshot key = %+v ok=%v, want key_49", k, ok)
	}
	// Stop waits for the loop, so no further build can be in flight afterwards.
	m.Stop()
	select {
	case s := <-pubs:
		t.Errorf("unexpected extra publish: version %d", s.Version())
	default:
	}
	if got := src.callCount("ListOrgs"); got != 3 {
		t.Errorf("builds = %d, want 3 (initial, gated, one follow-up)", got)
	}
}

// fakeClock records requested waits and lets the test release them one by one.
type fakeClock struct {
	mu     sync.Mutex
	delays []time.Duration
	asked  chan time.Duration
	fire   chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{asked: make(chan time.Duration, 64), fire: make(chan time.Time, 64)}
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.delays = append(c.delays, d)
	c.mu.Unlock()
	c.asked <- d
	return c.fire
}

func TestManagerKeepsLastGoodSnapshotWhenRebuildFails(t *testing.T) {
	src := newFakeSource(baseData())
	clk := newFakeClock()
	m, pubs := startManager(t, src, Options{After: clk.After})
	v1 := (<-pubs)

	src.setErr("ListBudgets", errBoom)
	src.signal()
	if d := waitFor(t, clk.asked, "retry wait"); d != time.Second {
		t.Errorf("first retry delay = %v, want 1s", d)
	}
	if m.Holder().Current() != v1 {
		t.Error("failed rebuild replaced the last good snapshot")
	}
	st := m.Status()
	if st.Failures != 1 || !errors.Is(st.LastError, errBoom) || st.Version != 1 {
		t.Errorf("Status = %+v, want 1 failure wrapping errBoom at version 1", st)
	}

	src.setErr("ListBudgets", nil)
	src.update(func(d *fakeData) {
		d.keys = append(d.keys, store.VirtualKey{ID: "key_new", OrgID: "org_1", KeyHash: "hashnew", KeyPrefix: "gw-dddddd"})
	})
	clk.fire <- time.Time{}
	v2 := waitFor(t, pubs, "version 2")
	if v2.Version() != 2 {
		t.Fatalf("Version() = %d, want 2", v2.Version())
	}
	if _, ok := v2.Key("hashnew"); !ok {
		t.Error("recovered snapshot lacks new data")
	}
	st = m.Status()
	if st.Failures != 0 || st.LastError != nil || st.Version != 2 {
		t.Errorf("Status after recovery = %+v", st)
	}
}

func TestManagerRetryBackoff(t *testing.T) {
	src := newFakeSource(baseData())
	clk := newFakeClock()
	m, pubs := startManager(t, src, Options{After: clk.After})
	<-pubs

	src.setFailAll(errBoom)
	src.signal()
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30}
	for i, w := range want {
		got := waitFor(t, clk.asked, fmt.Sprintf("retry wait %d", i+1))
		if got != w*time.Second {
			t.Errorf("retry %d delay = %v, want %v", i+1, got, w*time.Second)
		}
		if i < len(want)-1 {
			clk.fire <- time.Time{}
		}
	}

	// Recover: the next release builds successfully and resets the backoff.
	src.setFailAll(nil)
	clk.fire <- time.Time{}
	waitFor(t, pubs, "recovery publish")

	src.setFailAll(errBoom)
	src.signal()
	if got := waitFor(t, clk.asked, "wait after reset"); got != time.Second {
		t.Errorf("delay after success = %v, want reset to 1s", got)
	}
	if f := m.Status().Failures; f != 1 {
		t.Errorf("Failures = %d, want 1 (counter restarted)", f)
	}
}

func TestManagerStopWaitsForLoopAndIsIdempotent(t *testing.T) {
	src := newFakeSource(baseData())
	onPub, pubs := publishRecorder()
	m := NewManager(src, nil, Options{OnPublish: onPub})
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-pubs

	// Park the loop inside a build so Stop has something to wait for.
	inBuild := make(chan struct{})
	var once sync.Once
	src.setHook(func(ctx context.Context, method string) {
		if method != "ListOrgs" {
			return
		}
		once.Do(func() { close(inBuild) })
		<-ctx.Done() // returns only when Stop cancels the loop
	})
	src.signal()
	<-inBuild

	stopped := make(chan struct{})
	go func() { m.Stop(); close(stopped) }()
	waitFor(t, stopped, "Stop")
	m.Stop() // second call is a no-op

	select {
	case <-m.done:
	default:
		t.Error("loop still running after Stop returned")
	}
	if got := m.Holder().Current().Version(); got != 1 {
		t.Errorf("version after cancelled rebuild = %d, want 1", got)
	}
}

func TestManagerStopBeforeStartIsNoop(t *testing.T) {
	NewManager(newFakeSource(baseData()), nil, Options{}).Stop()
}

func TestManagerExitsWhenParentContextCancelled(t *testing.T) {
	src := newFakeSource(baseData())
	ctx, cancel := context.WithCancel(t.Context())
	m := NewManager(src, nil, Options{})
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	waitFor(t, m.done, "loop exit")
	if got := m.Holder().Current().Version(); got != 1 {
		t.Errorf("Version() = %d, want last snapshot kept", got)
	}
	m.Stop()
}

func TestManagerStopsWhenChangeFeedCloses(t *testing.T) {
	src := newFakeSource(baseData())
	var logs syncBuffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	m, _ := startManager(t, src, Options{Logger: log})

	src.closeChanges()
	waitFor(t, m.done, "loop exit")
	if got := m.Holder().Current().Version(); got != 1 {
		t.Errorf("Version() = %d, want last snapshot kept", got)
	}
	if !strings.Contains(logs.String(), "no longer refresh") {
		t.Errorf("missing warning in logs:\n%s", logs.String())
	}
}

func TestManagerCancelledContextClosingFeedIsSilent(t *testing.T) {
	src := newFakeSource(baseData())
	var logs syncBuffer
	ctx, cancel := context.WithCancel(t.Context())
	m := NewManager(src, nil, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	waitFor(t, m.done, "loop exit")
	if strings.Contains(logs.String(), "no longer refresh") {
		t.Errorf("warned although the context was cancelled:\n%s", logs.String())
	}
}

// syncBuffer is a bytes.Buffer safe for concurrent slog writes and reads.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

var _ io.Writer = (*syncBuffer)(nil)

func TestManagerWithSQLiteRebuildsOnWrite(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	org, err := st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}

	onPub, pubs := publishRecorder()
	m := NewManager(st, nil, Options{OnPublish: onPub})
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	if v := waitFor(t, pubs, "version 1").Version(); v != 1 {
		t.Fatalf("first version = %d", v)
	}

	// Non-config writes must not trigger a rebuild.
	if err := st.SetSetting(ctx, "k", "v"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertUsageRollups(ctx, []store.UsageRollup{{
		Granularity: store.GranularityMinute, BucketStart: time.Unix(1_700_000_000, 0).UTC(),
		KeyID: "k", Provider: "p", Model: "m", Status: 200, Requests: 1,
	}}); err != nil {
		t.Fatal(err)
	}

	gk, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: org.ID, Name: "k", KeyHash: gk.Hash, KeyPrefix: gk.Prefix, Metadata: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, pubs, "rebuild after CreateVirtualKey")
	if s.Version() != 2 {
		t.Errorf("Version() = %d, want 2 (settings and rollup writes must not rebuild)", s.Version())
	}
	if _, ok := s.Key(gk.Hash); !ok {
		t.Error("new key not resolvable by hash")
	}
}

func BenchmarkBuild(b *testing.B) {
	const nKeys, nProviders, nModels, nCreds = 10_000, 100, 1_000, 200
	d := fakeData{orgs: []store.Org{{ID: "org_1", Slug: "acme", Name: "Acme"}}}
	for i := range nKeys {
		d.keys = append(d.keys, store.VirtualKey{ID: fmt.Sprintf("key_%d", i), OrgID: "org_1", Name: "k", KeyHash: fmt.Sprintf("%064d", i), KeyPrefix: "gw-aaaaaa"})
	}
	for i := range nProviders {
		d.providers = append(d.providers, store.Provider{ID: fmt.Sprintf("prov_%d", i), OrgID: "org_1", Slug: fmt.Sprintf("p%d", i), Type: "openai", Enabled: true})
	}
	for i := range nModels {
		d.models = append(d.models, store.Model{ID: fmt.Sprintf("mdl_%d", i), ProviderID: fmt.Sprintf("prov_%d", i%nProviders), Name: fmt.Sprintf("m%d", i), Enabled: true})
	}
	for i := range nCreds {
		d.creds = append(d.creds, store.ProviderCredential{ID: fmt.Sprintf("cred_%d", i), ProviderID: fmt.Sprintf("prov_%d", i%nProviders), Ciphertext: fmt.Sprintf("ct%d", i), Weight: 1, Enabled: true})
	}
	src := newFakeSource(d)
	dec := &fakeDecrypter{}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Build(context.Background(), src, dec, 1, buildNow); err != nil {
			b.Fatal(err)
		}
	}
}
