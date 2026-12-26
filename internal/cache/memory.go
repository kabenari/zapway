// Package cache is the exact response cache (D6). It keeps response bodies in
// memory only, never on disk, and each one for at most its TTL. It does not
// decide who may read an entry: the caller puts the scope into the Key.
package cache

import (
	"container/list"
	"crypto/sha256"
	"sync"
	"time"
)

// Defaults applied to zero Options fields.
const (
	defaultMaxBytes = 64 << 20
	defaultMaxEntry = 1 << 20
)

// Key identifies an entry: a SHA-256 over everything that decides the response
// and who may read it.
type Key [sha256.Size]byte

// Entry is one cached response. Body is shared: neither side may change it
// after Set.
type Entry struct {
	Body []byte
	// Provider and Model name the target that produced Body.
	Provider, Model               string
	PromptTokens, CachedTokens    int
	CacheCreationTokens           int
	CompletionTokens, TotalTokens int
}

// Options bound a Memory. Zero values mean the default.
type Options struct {
	MaxBytes int              // all bodies together; default 64 MiB
	MaxEntry int              // one body; default 1 MiB
	Now      func() time.Time // default time.Now
}

// Memory is a size-bounded LRU of responses with a TTL per entry. It is safe
// for concurrent use.
type Memory struct {
	opts Options

	mu    sync.Mutex
	items map[Key]*list.Element
	order *list.List // front is the most recently used
	bytes int
}

type item struct {
	key     Key
	entry   Entry
	expires time.Time
	timer   *time.Timer // drops the body at its TTL even without traffic
}

// NewMemory returns an empty cache.
func NewMemory(o Options) *Memory {
	if o.MaxBytes <= 0 {
		o.MaxBytes = defaultMaxBytes
	}
	if o.MaxEntry <= 0 {
		o.MaxEntry = defaultMaxEntry
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Memory{opts: o, items: map[Key]*list.Element{}, order: list.New()}
}

// Get returns the live entry of k.
func (m *Memory) Get(k Key) (Entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	el, ok := m.items[k]
	if !ok {
		return Entry{}, false
	}
	it := el.Value.(*item)
	if !m.opts.Now().Before(it.expires) {
		m.remove(el)
		return Entry{}, false
	}
	m.order.MoveToFront(el)
	return it.entry, true
}

// Set stores e under k for ttl, evicting the least recently used entries to
// make room. A body over the entry limit, or a ttl of zero or less, stores
// nothing.
func (m *Memory) Set(k Key, e Entry, ttl time.Duration) {
	if ttl <= 0 || len(e.Body) > m.opts.MaxEntry || len(e.Body) > m.opts.MaxBytes {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if el, ok := m.items[k]; ok {
		m.remove(el)
	}
	for m.bytes+len(e.Body) > m.opts.MaxBytes {
		m.remove(m.order.Back())
	}
	it := &item{key: k, entry: e, expires: m.opts.Now().Add(ttl)}
	el := m.order.PushFront(it)
	m.items[k] = el
	m.bytes += len(e.Body)
	it.timer = time.AfterFunc(ttl, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.items[k] == el {
			m.remove(el)
		}
	})
}

// Len is the number of entries held.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

// remove drops el; m.mu is held.
func (m *Memory) remove(el *list.Element) {
	it := m.order.Remove(el).(*item)
	it.timer.Stop()
	delete(m.items, it.key)
	m.bytes -= len(it.entry.Body)
}
