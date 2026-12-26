package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"
)

// TokenPrefix starts every session token. It keeps session tokens visibly
// distinct from data-plane virtual keys ("gw-").
const TokenPrefix = "zws_"

const (
	defaultSessionTTL = 12 * time.Hour
	defaultSessionMax = 10_000
)

// Session is one live login.
type Session struct {
	UserID, OrgID string
	CreatedAt     time.Time
	ExpiresAt     time.Time
}

// SessionOptions tunes Sessions. Zero values mean the default.
type SessionOptions struct {
	TTL time.Duration    // absolute lifetime, no sliding window; default 12h
	Max int              // live-session cap; default 10_000
	Now func() time.Time // default time.Now
}

// Sessions is an in-memory server-side session table. It is safe for
// concurrent use and starts no goroutines: expired entries are pruned inside
// Create, so there is nothing to stop. Sessions are lost on restart.
type Sessions struct {
	ttl time.Duration
	max int
	now func() time.Time

	mu sync.Mutex
	m  map[[sha256.Size]byte]Session
}

// NewSessions returns an empty session table.
func NewSessions(o SessionOptions) *Sessions {
	if o.TTL <= 0 {
		o.TTL = defaultSessionTTL
	}
	if o.Max <= 0 {
		o.Max = defaultSessionMax
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Sessions{ttl: o.TTL, max: o.Max, now: o.Now, m: map[[sha256.Size]byte]Session{}}
}

// TTL returns the session lifetime.
func (s *Sessions) TTL() time.Duration { return s.ttl }

func hashToken(token string) [sha256.Size]byte { return sha256.Sum256([]byte(token)) }

// Create returns a token "zws_" + base64url(32 random bytes). Only the SHA-256
// of the token is kept. At Max, expired entries are pruned first, then the
// oldest is evicted.
func (s *Sessions) Create(userID, orgID string) (token string, sess Session) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		// The platform CSPRNG failing is unrecoverable; Go documents rand.Read as never failing.
		panic("auth: crypto/rand failed: " + err.Error())
	}
	token = TokenPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	now := s.now()
	sess = Session{UserID: userID, OrgID: orgID, CreatedAt: now, ExpiresAt: now.Add(s.ttl)}

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.m) >= s.max {
		for k, v := range s.m {
			if !now.Before(v.ExpiresAt) {
				delete(s.m, k)
			}
		}
	}
	for len(s.m) >= s.max {
		var oldestKey [sha256.Size]byte
		var oldest time.Time
		first := true
		for k, v := range s.m {
			if first || v.CreatedAt.Before(oldest) {
				oldestKey, oldest, first = k, v.CreatedAt, false
			}
		}
		delete(s.m, oldestKey)
	}
	s.m[hashToken(token)] = sess
	return token, sess
}

// Lookup returns the session for token. It is false when the token is unknown
// or expired.
func (s *Sessions) Lookup(token string) (Session, bool) {
	k := hashToken(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.m[k]
	if !ok {
		return Session{}, false
	}
	if !s.now().Before(sess.ExpiresAt) {
		delete(s.m, k)
		return Session{}, false
	}
	return sess, true
}

// Revoke removes one session.
func (s *Sessions) Revoke(token string) {
	k := hashToken(token)
	s.mu.Lock()
	delete(s.m, k)
	s.mu.Unlock()
}

// RevokeUser removes every session of a user and returns how many it removed.
func (s *Sessions) RevokeUser(userID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, v := range s.m {
		if v.UserID == userID {
			delete(s.m, k)
			n++
		}
	}
	return n
}

// RevokeOthers removes every session of a user except the one for keep.
func (s *Sessions) RevokeOthers(userID, keep string) int {
	k := hashToken(keep)
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for h, v := range s.m {
		if v.UserID == userID && h != k {
			delete(s.m, h)
			n++
		}
	}
	return n
}

// Len returns the number of stored sessions, expired ones included until pruned.
func (s *Sessions) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m)
}
