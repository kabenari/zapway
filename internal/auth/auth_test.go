package auth_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/secrets"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)} }
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func fastHasher() *auth.Hasher { return auth.NewHasher(auth.HasherOptions{Iterations: 1_000}) }

func TestHasherRoundTrip(t *testing.T) {
	h := fastHasher()
	pw := secrets.NewSecret("correct horse battery")
	enc, err := h.Hash(t.Context(), pw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "$pbkdf2-sha256$i=1000$") {
		t.Errorf("unexpected encoding %q", enc)
	}
	ok, rehash, err := h.Verify(t.Context(), pw, enc)
	if err != nil || !ok || rehash {
		t.Errorf("Verify = %v, %v, %v; want true, false, nil", ok, rehash, err)
	}
	ok, _, err = h.Verify(t.Context(), secrets.NewSecret("wrong horse battery"), enc)
	if err != nil || ok {
		t.Errorf("wrong password: ok=%v err=%v", ok, err)
	}
	enc2, err := h.Hash(t.Context(), pw)
	if err != nil {
		t.Fatal(err)
	}
	if enc == enc2 {
		t.Error("same password hashed twice gave the same encoding (salt is not random)")
	}
}

func TestHasherRejectsMalformedHash(t *testing.T) {
	good, err := fastHasher().Hash(t.Context(), secrets.NewSecret("correct horse battery"))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(good, "$") // "", scheme, i=, salt, dk
	with := func(i int, v string) string {
		p := append([]string(nil), parts...)
		p[i] = v
		return strings.Join(p, "$")
	}
	tests := []struct{ name, enc string }{
		{"empty", ""},
		{"not a hash", "hunter2"},
		{"unknown scheme", with(1, "md5")},
		{"iterations zero", with(2, "i=0")},
		{"iterations over bound", with(2, "i=10000001")},
		{"iterations not a number", with(2, "i=abc")},
		{"missing i= prefix", with(2, "1000")},
		{"short salt", with(3, "AAAA")},
		{"bad base64 salt", with(3, "!!!!")},
		{"bad base64 dk", with(4, "!!!!")},
		{"too few parts", "$pbkdf2-sha256$i=1000$AAAA"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ok, _, err := fastHasher().Verify(t.Context(), secrets.NewSecret("x"), tt.enc)
			if ok || !errors.Is(err, auth.ErrInvalidHash) {
				t.Errorf("Verify = %v, %v; want false, ErrInvalidHash", ok, err)
			}
		})
	}
}

func TestHasherNeedsRehash(t *testing.T) {
	pw := secrets.NewSecret("correct horse battery")
	enc, err := fastHasher().Hash(t.Context(), pw)
	if err != nil {
		t.Fatal(err)
	}
	ok, rehash, err := auth.NewHasher(auth.HasherOptions{Iterations: 2_000}).Verify(t.Context(), pw, enc)
	if err != nil || !ok || !rehash {
		t.Errorf("Verify = %v, %v, %v; want true, true, nil", ok, rehash, err)
	}
}

func TestHasherDefaultIterations(t *testing.T) {
	if got := auth.NewHasher(auth.HasherOptions{}).Iterations(); got != 600_000 {
		t.Errorf("default iterations = %d, want 600000", got)
	}
}

func TestValidatePassword(t *testing.T) {
	tests := []struct {
		name string
		n    int
		ok   bool
	}{
		{"11 rejected", 11, false},
		{"12 accepted", 12, true},
		{"256 accepted", 256, true},
		{"257 rejected", 257, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pw := strings.Repeat("a", tt.n)
			err := auth.ValidatePassword(secrets.NewSecret(pw))
			if (err == nil) != tt.ok {
				t.Fatalf("err = %v, want ok=%v", err, tt.ok)
			}
			if err != nil {
				if !errors.Is(err, auth.ErrPasswordPolicy) {
					t.Errorf("err = %v, want ErrPasswordPolicy", err)
				}
				if strings.Contains(err.Error(), pw) {
					t.Error("error contains the password")
				}
			}
		})
	}
}

func TestHasherManyCallersOneSlot(t *testing.T) {
	h := auth.NewHasher(auth.HasherOptions{Iterations: 1_000, MaxConcurrent: 1})
	var wg sync.WaitGroup
	for range 4 { // more callers than slots must all complete, serialised
		wg.Go(func() {
			if _, err := h.Hash(t.Context(), secrets.NewSecret("correct horse battery")); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestHasherNeverFormatsPassword(t *testing.T) {
	const pw = "super-secret-passphrase"
	h := fastHasher()
	enc, err := h.Hash(t.Context(), secrets.NewSecret(pw))
	if err != nil {
		t.Fatal(err)
	}
	_, _, verr := h.Verify(t.Context(), secrets.NewSecret(pw), "bogus")
	for _, s := range []string{fmt.Sprintf("%v", h), fmt.Sprintf("%+v", h), enc, verr.Error(),
		fmt.Sprintf("%v", secrets.NewSecret(pw))} {
		if strings.Contains(s, pw) {
			t.Errorf("output %q contains the password", s)
		}
	}
	h.VerifyDummy(t.Context(), secrets.NewSecret(pw)) // must not panic
}

func TestSessionsCreateLookupRevoke(t *testing.T) {
	s := auth.NewSessions(auth.SessionOptions{})
	tok, sess := s.Create("usr_1", "org_1")
	if !strings.HasPrefix(tok, auth.TokenPrefix) {
		t.Errorf("token %q lacks prefix", tok)
	}
	got, ok := s.Lookup(tok)
	if !ok || got != sess || got.UserID != "usr_1" || got.OrgID != "org_1" {
		t.Errorf("Lookup = %+v, %v", got, ok)
	}
	if _, ok := s.Lookup(tok + "x"); ok {
		t.Error("altered token found")
	}
	s.Revoke(tok)
	if _, ok := s.Lookup(tok); ok {
		t.Error("revoked token found")
	}
	if s.Len() != 0 {
		t.Errorf("Len = %d, want 0", s.Len())
	}
}

func TestSessionsExpire(t *testing.T) {
	c := newClock()
	s := auth.NewSessions(auth.SessionOptions{TTL: time.Hour, Now: c.Now})
	tok, _ := s.Create("u", "o")
	c.Advance(59 * time.Minute)
	if _, ok := s.Lookup(tok); !ok {
		t.Fatal("session expired early")
	}
	c.Advance(2 * time.Minute)
	if _, ok := s.Lookup(tok); ok {
		t.Error("session did not expire")
	}
}

func TestSessionsCapEvictsOldest(t *testing.T) {
	c := newClock()
	s := auth.NewSessions(auth.SessionOptions{Max: 2, Now: c.Now})
	t1, _ := s.Create("u1", "o")
	c.Advance(time.Second)
	t2, _ := s.Create("u2", "o")
	c.Advance(time.Second)
	t3, _ := s.Create("u3", "o")
	if s.Len() != 2 {
		t.Fatalf("Len = %d, want 2", s.Len())
	}
	if _, ok := s.Lookup(t1); ok {
		t.Error("oldest session survived")
	}
	for _, tok := range []string{t2, t3} {
		if _, ok := s.Lookup(tok); !ok {
			t.Error("newer session evicted")
		}
	}
}

func TestSessionsRevokeUser(t *testing.T) {
	s := auth.NewSessions(auth.SessionOptions{})
	a1, _ := s.Create("a", "o")
	a2, _ := s.Create("a", "o")
	b, _ := s.Create("b", "o")
	if n := s.RevokeUser("a"); n != 2 {
		t.Errorf("RevokeUser = %d, want 2", n)
	}
	for _, tok := range []string{a1, a2} {
		if _, ok := s.Lookup(tok); ok {
			t.Error("revoked user's session found")
		}
	}
	if _, ok := s.Lookup(b); !ok {
		t.Error("other user's session revoked")
	}
}

func TestSessionsConcurrentUse(t *testing.T) {
	s := auth.NewSessions(auth.SessionOptions{Max: 50})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 200 {
				tok, _ := s.Create(fmt.Sprintf("u%d", g), "o")
				s.Lookup(tok)
				if i%3 == 0 {
					s.Revoke(tok)
				}
				if i%50 == 0 {
					s.RevokeUser(fmt.Sprintf("u%d", g))
				}
			}
		})
	}
	wg.Wait()
	if s.Len() > 50 {
		t.Errorf("Len = %d exceeds cap", s.Len())
	}
}

func TestThrottleBlocksAfterMaxFailures(t *testing.T) {
	c := newClock()
	th := auth.NewThrottle(auth.ThrottleOptions{MaxFailures: 3, Window: time.Minute, Now: c.Now})
	for i := range 3 {
		if ok, _ := th.Allow("k"); !ok {
			t.Fatalf("blocked after %d failures", i)
		}
		th.Failure("k")
	}
	ok, retry := th.Allow("k")
	if ok || retry <= 0 || retry > time.Minute {
		t.Errorf("Allow = %v, %v; want blocked with retry in (0, 1m]", ok, retry)
	}
	if ok, _ := th.Allow("other"); !ok {
		t.Error("unrelated key blocked")
	}
}

func TestThrottleSuccessClearsKey(t *testing.T) {
	th := auth.NewThrottle(auth.ThrottleOptions{MaxFailures: 1})
	th.Failure("k")
	th.Success("k")
	if ok, _ := th.Allow("k"); !ok {
		t.Error("blocked after Success")
	}
}

func TestThrottleWindowExpires(t *testing.T) {
	c := newClock()
	th := auth.NewThrottle(auth.ThrottleOptions{MaxFailures: 1, Window: time.Minute, Now: c.Now})
	th.Failure("k")
	if ok, _ := th.Allow("k"); ok {
		t.Fatal("not blocked")
	}
	c.Advance(time.Minute)
	if ok, _ := th.Allow("k"); !ok {
		t.Error("still blocked after the window")
	}
}

func TestThrottleBoundedEntries(t *testing.T) {
	th := auth.NewThrottle(auth.ThrottleOptions{MaxEntries: 5})
	for i := range 100 {
		th.Failure(fmt.Sprintf("k%d", i))
		if th.Len() > 5 {
			t.Fatalf("Len = %d exceeds cap", th.Len())
		}
	}
}
