package dataplane

// The conversations smart routing follows (WI-88): for each, its share draw and
// the strongest target it has used. In memory only, keyed by an HMAC with a key
// made at start and never stored, so nothing here can be turned back into text.

import (
	"container/list"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"sync"
	"time"
)

const (
	maxConversations = 50_000
	conversationIdle = 24 * time.Hour
)

type conversationID [sha256.Size]byte

type conversation struct {
	id     conversationID
	draw   int
	target string // name of the strongest target used
	seen   time.Time
}

// conversations is safe for concurrent use. It is per process.
type conversations struct {
	secret [32]byte
	now    func() time.Time
	max    int

	mu   sync.Mutex
	m    map[conversationID]*list.Element
	used *list.List // most recently used first
}

func newConversations(now func() time.Time) *conversations {
	c := &conversations{now: now, max: maxConversations, m: map[conversationID]*list.Element{}, used: list.New()}
	_, _ = rand.Read(c.secret[:]) // never fails
	return c
}

// id names the conversation of a key, a config and a first user message.
func (c *conversations) id(keyID, configID, firstUser string) conversationID {
	h := hmac.New(sha256.New, c.secret[:])
	for _, part := range []string{keyID, configID, firstUser} {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	return conversationID(h.Sum(nil))
}

// lookup returns a live entry and marks it used. c.mu is held.
func (c *conversations) lookup(id conversationID, now time.Time) *conversation {
	e := c.m[id]
	if e == nil {
		return nil
	}
	v := e.Value.(*conversation)
	if now.Sub(v.seen) >= conversationIdle {
		c.used.Remove(e)
		delete(c.m, id)
		return nil
	}
	v.seen = now
	c.used.MoveToFront(e)
	return v
}

// get returns what is known of a conversation.
func (c *conversations) get(id conversationID) (draw int, target string, ok bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.lookup(id, now)
	if v == nil {
		return 0, "", false
	}
	return v.draw, v.target, true
}

// raise records that a conversation used target. rank orders the targets of its
// config, weakest first; a weaker one never replaces a stronger one.
func (c *conversations) raise(id conversationID, draw int, target string, rank func(string) int) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if v := c.lookup(id, now); v != nil {
		v.draw = draw
		if rank(target) > rank(v.target) {
			v.target = target
		}
		return
	}
	c.m[id] = c.used.PushFront(&conversation{id: id, draw: draw, target: target, seen: now})
	for e := c.used.Back(); e != nil; e = c.used.Back() {
		v := e.Value.(*conversation)
		if c.used.Len() <= c.max && now.Sub(v.seen) < conversationIdle {
			return
		}
		c.used.Remove(e)
		delete(c.m, v.id)
	}
}
