package telemetry

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

func openStore(t *testing.T) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// want is the independent oracle for one expected rollup row.
type want struct {
	requests, in, out, latSum int64
	lat                       [10]int64
}

func TestPipelineRollupsAppear(t *testing.T) {
	st := openStore(t)
	p := startPipe(t, st, Options{FlushInterval: time.Hour})

	exp := map[string]*want{}
	key := func(minute int64, k string, status int, tag string) string {
		return fmt.Sprintf("%d|%s|%d|%s", minute, k, status, tag)
	}
	for i := range 12 {
		ev := testEvent(fmt.Sprintf("key%d", i%3))
		ev.Time = baseTime.Add(time.Duration(i%2) * time.Minute)
		ev.Status = []int{200, 429}[(i/3)%2]
		ev.Usage.PromptTokens = i + 1
		ev.Usage.CompletionTokens = 2
		ev.Latency = 10 * time.Millisecond
		if i%2 == 1 {
			ev.Latency = 100 * time.Millisecond
		}
		ev.Tags = map[string]string{"team": "x", "env": "prod"}
		p.Emit(ev)

		minute := ev.Time.Truncate(time.Minute).Unix()
		for _, tag := range []string{"", "env=prod", "team=x"} {
			k := key(minute, ev.KeyID, ev.Status, tag)
			w := exp[k]
			if w == nil {
				w = &want{}
				exp[k] = w
			}
			w.requests++
			w.in += int64(i + 1)
			w.out += 2
			w.latSum += ev.Latency.Milliseconds()
			w.lat[store.LatencyBucket(ev.Latency.Milliseconds())]++
		}
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	rows, err := st.ListUsageRollups(t.Context(), store.RollupFilter{Granularity: store.GranularityMinute})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(exp) {
		t.Fatalf("rows = %d, want %d", len(rows), len(exp))
	}
	var totalReq int64
	slices := 0
	for _, r := range rows {
		w := exp[key(r.BucketStart.Unix(), r.KeyID, r.Status, r.Tag)]
		if w == nil {
			t.Errorf("unexpected row %+v", r)
			continue
		}
		if r.Requests != w.requests || r.InputTokens != w.in || r.OutputTokens != w.out || r.LatencyMsSum != w.latSum || r.LatencyBuckets != w.lat {
			t.Errorf("row %s/%d/%q = req %d in %d out %d lat %d %v, want %+v", r.KeyID, r.Status, r.Tag, r.Requests, r.InputTokens, r.OutputTokens, r.LatencyMsSum, r.LatencyBuckets, *w)
		}
		if r.Provider != "ollama" || r.Model != "llama3.2" {
			t.Errorf("row provider/model = %q/%q", r.Provider, r.Model)
		}
		if r.Tag == "" {
			totalReq += r.Requests
		} else {
			slices++
		}
	}
	if totalReq != 12 {
		t.Errorf("sum of tag=\"\" requests = %d, want 12", totalReq)
	}
	if slices == 0 {
		t.Error("no tag-slice rows written")
	}
}

func TestPipelineRollupsAddAcrossFlushes(t *testing.T) {
	st := openStore(t)
	p := startPipe(t, st, Options{FlushInterval: time.Hour})
	for range 3 {
		p.Emit(testEvent("same"))
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		p.Emit(testEvent("same"))
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListUsageRollups(t.Context(), store.RollupFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 (the upsert is additive)", len(rows))
	}
	if r := rows[0]; r.Requests != 5 || r.InputTokens != 15 || r.OutputTokens != 10 {
		t.Errorf("row = req %d in %d out %d, want 5/15/10", r.Requests, r.InputTokens, r.OutputTokens)
	}
}

func TestPipelineConcurrentEmitRealStore(t *testing.T) {
	st := openStore(t)
	p := startPipe(t, st, Options{})
	const goroutines, per = 16, 2000
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			for i := range per {
				ev := testEvent(fmt.Sprintf("c%d", g))
				ev.Tags = map[string]string{"n": fmt.Sprint(i % 3)}
				p.Emit(ev)
			}
		})
	}
	wg.Wait()
	shutdown(t, p)
	rows, err := st.ListUsageRollups(t.Context(), store.RollupFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, r := range rows {
		if r.Tag == "" {
			sum += r.Requests
		}
	}
	if sum != goroutines*per {
		t.Errorf("sum of requests = %d, want %d", sum, goroutines*per)
	}
	if s := p.Stats(); s.LostRows != 0 || s.LateEvents != 0 {
		t.Errorf("LostRows = %d, LateEvents = %d, want 0, 0", s.LostRows, s.LateEvents)
	}
}
