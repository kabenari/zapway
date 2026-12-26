// Package affinity remembers which target holds each stored /v1/responses reply
// (D2), per virtual key. The request path reads and writes memory only; one
// background goroutine writes the changes to the store, and Start loads them
// back. It holds ids and counts, never content.
package affinity

import (
	"container/list"
	"context"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// Ref and Entry are the store's row types, named here so the data plane, which
// must not import the store, can use the table.
type (
	Ref   = store.ResponseRef
	Entry = store.ResponseAffinity
)

const (
	// TTL is how long a response can be continued (D2).
	TTL = 30 * 24 * time.Hour

	defaultMax      = 200_000
	defaultInterval = time.Second
	pruneInterval   = time.Hour
)

// Options configure a Table. Zero values mean the default.
type Options struct {
	// Store persists the entries. nil keeps them in memory only.
	Store    store.ResponseAffinities
	Max      int           // entries held; the oldest go first; default 200000
	Interval time.Duration // between writes; default 1s
	Logger   *slog.Logger
	Now      func() time.Time
}

// Table is the in-memory affinity table. It is safe for concurrent use.
type Table struct {
	o Options

	mu      sync.Mutex
	entries map[store.ResponseRef]*list.Element // of store.ResponseAffinity
	order   *list.List                          // oldest first
	// pending holds the changes not yet written; nil means delete. It is
	// unused without a store.
	pending map[store.ResponseRef]*store.ResponseAffinity

	writing sync.Mutex // one flush at a time
	stop    chan struct{}
	done    chan struct{}
}

// New returns an empty Table.
func New(o Options) *Table {
	if o.Max <= 0 {
		o.Max = defaultMax
	}
	if o.Interval <= 0 {
		o.Interval = defaultInterval
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Table{o: o, entries: map[store.ResponseRef]*list.Element{}, order: list.New(),
		pending: map[store.ResponseRef]*store.ResponseAffinity{}}
}

// Get returns the unexpired entry ref names. Another key's response is a
// different ref, so it is never found.
func (t *Table) Get(ref store.ResponseRef) (store.ResponseAffinity, bool) {
	now := t.o.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	el, ok := t.entries[ref]
	if !ok {
		return store.ResponseAffinity{}, false
	}
	a := el.Value.(store.ResponseAffinity)
	if !now.Before(a.ExpiresAt) {
		return store.ResponseAffinity{}, false
	}
	return a, true
}

// Put records a. A zero ExpiresAt means TTL from now.
func (t *Table) Put(a store.ResponseAffinity) {
	if a.ExpiresAt.IsZero() {
		a.ExpiresAt = t.o.Now().Add(TTL)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.set(a)
	t.queue(a.ResponseRef, &a)
}

// Delete forgets ref.
func (t *Table) Delete(ref store.ResponseRef) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if el, ok := t.entries[ref]; ok {
		t.order.Remove(el)
		delete(t.entries, ref)
		t.queue(ref, nil)
	}
}

// set stores a in memory. The caller holds mu.
func (t *Table) set(a store.ResponseAffinity) {
	if el, ok := t.entries[a.ResponseRef]; ok {
		el.Value = a
		return
	}
	t.entries[a.ResponseRef] = t.order.PushBack(a)
	for len(t.entries) > t.o.Max {
		old := t.order.Remove(t.order.Front()).(store.ResponseAffinity)
		delete(t.entries, old.ResponseRef)
	}
}

// queue marks a change for the writer. The caller holds mu. While the store is
// failing the queue stops growing at Max; what it misses is lost on restart.
func (t *Table) queue(ref store.ResponseRef, a *store.ResponseAffinity) {
	if t.o.Store == nil {
		return
	}
	if _, ok := t.pending[ref]; ok || len(t.pending) < t.o.Max {
		t.pending[ref] = a
	}
}

// Start loads the stored entries and starts the writer. It is a no-op without a
// store. Call it once, before requests are served.
func (t *Table) Start(ctx context.Context) error {
	if t.o.Store == nil {
		return nil
	}
	rows, err := t.o.Store.ListResponseAffinities(ctx, t.o.Now(), t.o.Max)
	if err != nil {
		return err
	}
	t.mu.Lock()
	for i := len(rows) - 1; i >= 0; i-- {
		t.set(rows[i])
	}
	t.mu.Unlock()
	t.stop, t.done = make(chan struct{}), make(chan struct{})
	go t.run(ctx)
	return nil
}

func (t *Table) run(ctx context.Context) {
	defer close(t.done)
	flush := time.NewTicker(t.o.Interval)
	defer flush.Stop()
	prune := time.NewTicker(pruneInterval)
	defer prune.Stop()
	for {
		select {
		case <-t.stop:
			return
		case <-ctx.Done():
			return
		case <-flush.C:
			if err := t.Flush(ctx); err != nil {
				t.o.Logger.Error("response affinity was not saved", "error", err.Error())
			}
		case <-prune.C:
			if err := t.o.Store.PruneResponseAffinities(ctx, t.o.Now()); err != nil {
				t.o.Logger.Error("response affinity was not pruned", "error", err.Error())
			}
		}
	}
}

// Flush writes the pending changes. A failed write is retried next time.
func (t *Table) Flush(ctx context.Context) error {
	t.writing.Lock()
	defer t.writing.Unlock()
	t.mu.Lock()
	batch := t.pending
	t.pending = map[store.ResponseRef]*store.ResponseAffinity{}
	t.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	var put []store.ResponseAffinity
	var del []store.ResponseRef
	for ref, a := range batch {
		if a == nil {
			del = append(del, ref)
		} else {
			put = append(put, *a)
		}
	}
	err := t.o.Store.SaveResponseAffinities(ctx, put, del)
	if err != nil {
		t.mu.Lock()
		maps.Copy(batch, t.pending) // newer changes win
		t.pending = batch
		t.mu.Unlock()
	}
	return err
}

// Shutdown stops the writer and writes what is left.
func (t *Table) Shutdown(ctx context.Context) error {
	if t.stop == nil {
		return nil
	}
	close(t.stop)
	<-t.done
	t.stop = nil
	return t.Flush(ctx)
}
