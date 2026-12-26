package cache

import (
	"testing"
	"time"
)

func TestMemory(t *testing.T) {
	now := time.Unix(0, 0)
	m := NewMemory(Options{MaxBytes: 10, MaxEntry: 6, Now: func() time.Time { return now }})
	a, b, c := Key{1}, Key{2}, Key{3}
	set := func(k Key, body string, ttl time.Duration) { m.Set(k, Entry{Body: []byte(body)}, ttl) }
	has := func(k Key) bool { _, ok := m.Get(k); return ok }

	set(a, "1234567", time.Hour) // over the entry limit
	set(a, "1234", 0)            // no TTL
	if m.Len() != 0 {
		t.Fatal("stored what it must not")
	}
	set(a, "1234", time.Hour)
	set(b, "1234", time.Hour)
	if !has(a) { // a is now the most recently used
		t.Fatal("a lost")
	}
	set(c, "1234", time.Hour)
	if !has(a) || has(b) || !has(c) {
		t.Fatal("least recently used entry must go")
	}
	now = now.Add(time.Hour)
	if has(a) || m.Len() != 1 {
		t.Fatal("expired entry served or kept")
	}
}

func TestMemoryDropsWithoutTraffic(t *testing.T) {
	m := NewMemory(Options{})
	m.Set(Key{1}, Entry{Body: []byte("x")}, time.Millisecond)
	for deadline := time.Now().Add(5 * time.Second); m.Len() != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("body kept past its TTL")
		}
	}
}
