package affinity

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

func entry(key, id string) store.ResponseAffinity {
	return store.ResponseAffinity{ResponseRef: store.ResponseRef{KeyID: key, ResponseID: id}, OrgID: "org", ProviderID: "prov", Slug: "p/m", Tokens: 7}
}

func TestTableScopesExpiresAndCaps(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tb := New(Options{Max: 2, Now: func() time.Time { return now }})
	tb.Put(entry("k1", "r1"))
	if _, ok := tb.Get(store.ResponseRef{KeyID: "k2", ResponseID: "r1"}); ok {
		t.Fatal("another key found the response")
	}
	tb.Put(entry("k1", "r2"))
	tb.Put(entry("k1", "r3"))
	if _, ok := tb.Get(store.ResponseRef{KeyID: "k1", ResponseID: "r1"}); ok {
		t.Fatal("the oldest entry was not evicted")
	}
	now = now.Add(TTL)
	if _, ok := tb.Get(store.ResponseRef{KeyID: "k1", ResponseID: "r3"}); ok {
		t.Fatal("an expired entry was found")
	}
}

func TestTableSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	open := func() *Table {
		tb := New(Options{Store: st, Interval: time.Hour})
		if err := tb.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return tb
	}
	a := open()
	a.Put(entry("k", "kept"))
	a.Put(entry("k", "gone"))
	if err := a.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	a.Delete(entry("k", "gone").ResponseRef)
	if err := a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	b := open()
	defer func() { _ = b.Shutdown(ctx) }()
	got, ok := b.Get(entry("k", "kept").ResponseRef)
	if !ok || got.Slug != "p/m" || got.Tokens != 7 {
		t.Fatalf("kept = %+v, %v", got, ok)
	}
	if _, ok := b.Get(entry("k", "gone").ResponseRef); ok {
		t.Fatal("a deleted entry came back")
	}
}
