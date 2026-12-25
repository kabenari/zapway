package credpool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// fakeClock is a settable clock, so cooldown expiry is an advance, not a wait.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

const secretText = "sk-super-secret-credpool-0042"

func creds(weights ...int) []provider.Credential {
	out := make([]provider.Credential, len(weights))
	for i, w := range weights {
		id := string(rune('a' + i))
		out[i] = provider.Credential{ID: id, Label: "label-" + id, Secret: secrets.NewSecret(secretText + id), Weight: w}
	}
	return out
}

func newPool(t *testing.T, weights ...int) (*Pool, *fakeClock) {
	t.Helper()
	clk := newClock()
	return New(creds(weights...), Options{Now: clk.Now}), clk
}

func picks(t *testing.T, p *Pool, n int) string {
	t.Helper()
	var sb strings.Builder
	for range n {
		c, err := p.Pick(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		sb.WriteString(c.ID)
	}
	return sb.String()
}

func quota(ra time.Duration) error {
	return &gwerr.Error{Kind: gwerr.KindQuota, Status: 429, RetryAfter: ra}
}

func authErr(ra time.Duration) error {
	return &gwerr.Error{Kind: gwerr.KindAuth, Status: 401, RetryAfter: ra}
}

// coolingFor returns how long credential id stays on cooldown from now.
func coolingFor(p *Pool, clk *fakeClock, id string) time.Duration {
	for _, s := range p.States() {
		if s.ID == id {
			if s.CoolingUntil.IsZero() {
				return 0
			}
			return s.CoolingUntil.Sub(clk.Now())
		}
	}
	return -1
}

func TestPickIsSmoothWeightedRoundRobin(t *testing.T) {
	p, _ := newPool(t, 5, 1, 1)
	if got, want := picks(t, p, 7), "aabacaa"; got != want {
		t.Fatalf("first 7 picks = %q, want %q", got, want)
	}
	p, _ = newPool(t, 5, 1, 1)
	got := picks(t, p, 700)
	for id, want := range map[string]int{"a": 500, "b": 100, "c": 100} {
		if n := strings.Count(got, id); n != want {
			t.Errorf("%s picked %d times, want %d", id, n, want)
		}
	}
}

func TestPickEqualWeightsRotatesInOrder(t *testing.T) {
	p, _ := newPool(t, 1, 1, 1)
	if got, want := picks(t, p, 6), "abcabc"; got != want {
		t.Fatalf("picks = %q, want %q", got, want)
	}
}

func TestPickTreatsWeightBelowOneAsOne(t *testing.T) {
	for _, w := range []int{0, -3} {
		p, _ := newPool(t, 1, w)
		got := picks(t, p, 10)
		if strings.Count(got, "b") != 5 {
			t.Errorf("weight %d: picks %q, want b picked 5 times", w, got)
		}
	}
}

func TestPickSingleCredential(t *testing.T) {
	p, clk := newPool(t, 3)
	if got := picks(t, p, 3); got != "aaa" {
		t.Fatalf("picks = %q", got)
	}
	p.Report("a", quota(0))
	if got := picks(t, p, 3); got != "aaa" {
		t.Fatalf("picks after 429 = %q", got)
	}
	clk.Advance(time.Hour)
	if got := picks(t, p, 3); got != "aaa" {
		t.Fatalf("picks after cooldown = %q", got)
	}
}

func TestPickEmptyPoolReturnsErrNoCredentials(t *testing.T) {
	p := New(nil, Options{})
	_, err := p.Pick(t.Context())
	if !errors.Is(err, provider.ErrNoCredentials) {
		t.Fatalf("err = %v, want ErrNoCredentials", err)
	}
	p.Report("x", quota(0)) // must not panic
}

func TestPickHonoursCancelledContext(t *testing.T) {
	p, _ := newPool(t, 1, 1)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Pick(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	// The cancelled Pick consumed no turn: rotation still starts at a.
	if got := picks(t, p, 2); got != "ab" {
		t.Fatalf("picks = %q, want ab", got)
	}
}

func TestReportQuotaSkipsCredentialUntilCooldownEnds(t *testing.T) {
	p, clk := newPool(t, 1, 1)
	p.Report("a", quota(30*time.Second))
	if got := picks(t, p, 20); got != strings.Repeat("b", 20) {
		t.Fatalf("picks while cooling = %q", got)
	}
	clk.Advance(29 * time.Second)
	if got := picks(t, p, 5); strings.Contains(got, "a") {
		t.Fatalf("a returned before cooldown ended: %q", got)
	}
	clk.Advance(time.Second)
	if got := picks(t, p, 10); !strings.Contains(got, "a") || !strings.Contains(got, "b") {
		t.Fatalf("picks after cooldown = %q, want both", got)
	}
}

func TestCooldownUsesRetryAfterWhenPresent(t *testing.T) {
	p, clk := newPool(t, 1, 1)
	p.Report("a", quota(7*time.Second))
	if got := coolingFor(p, clk, "a"); got != 7*time.Second {
		t.Fatalf("cooldown = %v, want 7s", got)
	}
}

func TestCooldownClampsRetryAfterToMax(t *testing.T) {
	p, clk := newPool(t, 1, 1)
	p.Report("a", quota(24*time.Hour))
	if got := coolingFor(p, clk, "a"); got != DefaultMaxCooldown {
		t.Fatalf("huge Retry-After cooldown = %v, want %v", got, DefaultMaxCooldown)
	}
	p.Report("b", quota(100*time.Millisecond))
	if got := coolingFor(p, clk, "b"); got != time.Second {
		t.Fatalf("tiny Retry-After cooldown = %v, want 1s", got)
	}
}

func TestCooldownBackoffLadderDoubles(t *testing.T) {
	p, clk := newPool(t, 1, 1)
	want := []time.Duration{10, 20, 40, 80, 160, 300, 300, 300}
	for i, w := range want {
		w *= time.Second
		p.Report("a", quota(0))
		if got := coolingFor(p, clk, "a"); got != w {
			t.Fatalf("step %d: cooldown = %v, want %v", i+1, got, w)
		}
		clk.Advance(w) // expire, so the next 429 is a new streak step
	}
}

func TestSuccessResetsStreakOnlyWhenNotCooling(t *testing.T) {
	p, clk := newPool(t, 1, 1)
	streak := func() int { return p.States()[0].Streak }

	p.Report("a", quota(0))
	p.Report("a", nil) // still cooling: an in-flight success must not undo the ladder
	if got := streak(); got != 1 {
		t.Fatalf("streak after success while cooling = %d, want 1", got)
	}
	if got := coolingFor(p, clk, "a"); got != 10*time.Second {
		t.Fatalf("success shortened the cooldown: %v", got)
	}

	clk.Advance(10 * time.Second)
	p.Report("a", nil)
	if got := streak(); got != 0 {
		t.Fatalf("streak after success post-expiry = %d, want 0", got)
	}
	p.Report("a", quota(0))
	if got := coolingFor(p, clk, "a"); got != 10*time.Second {
		t.Fatalf("ladder did not restart: %v", got)
	}
}

func TestQuotaBurstWhileCoolingCountsOnce(t *testing.T) {
	p, clk := newPool(t, 1, 1)
	for range 5 {
		p.Report("a", quota(0))
	}
	if s := p.States()[0]; s.Streak != 1 {
		t.Fatalf("streak = %d, want 1", s.Streak)
	}
	if got := coolingFor(p, clk, "a"); got != 10*time.Second {
		t.Fatalf("cooldown = %v, want 10s", got)
	}

	// A later Retry-After extends the end time only when it ends later.
	p.Report("a", quota(60*time.Second))
	if got := coolingFor(p, clk, "a"); got != 60*time.Second {
		t.Fatalf("extended cooldown = %v, want 60s", got)
	}
	p.Report("a", quota(5*time.Second))
	if got := coolingFor(p, clk, "a"); got != 60*time.Second {
		t.Fatalf("a shorter Retry-After shortened the cooldown: %v", got)
	}
	if s := p.States()[0]; s.Streak != 1 {
		t.Fatalf("streak after extension = %d, want 1", s.Streak)
	}
}

func TestAuthErrorCoolsForAuthCooldown(t *testing.T) {
	clk := newClock()
	p := New(creds(1, 1), Options{Now: clk.Now, AuthCooldown: 90 * time.Second})
	p.Report("a", authErr(5*time.Second))
	if got := coolingFor(p, clk, "a"); got != 90*time.Second {
		t.Fatalf("auth cooldown = %v, want 90s (Retry-After ignored)", got)
	}
	if s := p.States()[0]; s.Streak != 0 {
		t.Fatalf("streak = %d, want 0", s.Streak)
	}
	if got := picks(t, p, 6); strings.Contains(got, "a") {
		t.Fatalf("auth-failed key still picked: %q", got)
	}
}

func TestOtherErrorKindsDoNotCool(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{"retryable", &gwerr.Error{Kind: gwerr.KindRetryable, Status: 503}},
		{"bad request", &gwerr.Error{Kind: gwerr.KindBadRequest, Status: 400}},
		{"upstream", &gwerr.Error{Kind: gwerr.KindUpstream}},
		{"plain error", errors.New("boom")},
		{"canceled", context.Canceled},
		{"deadline", context.DeadlineExceeded},
		{"wrapped canceled", fmt.Errorf("attempt: %w", context.Canceled)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, clk := newPool(t, 1, 1)
			p.Report("a", tt.err)
			if got := coolingFor(p, clk, "a"); got != 0 {
				t.Fatalf("cooling for %v", got)
			}
			if s := p.States()[0]; s.Streak != 0 {
				t.Fatalf("streak = %d", s.Streak)
			}
		})
	}
}

func TestReportWrappedQuotaErrorCools(t *testing.T) {
	p, clk := newPool(t, 1, 1)
	p.Report("a", fmt.Errorf("attempt 1: %w", quota(0)))
	if got := coolingFor(p, clk, "a"); got != 10*time.Second {
		t.Fatalf("cooldown = %v, want 10s", got)
	}
}

func TestReportUnknownCredentialIsIgnored(t *testing.T) {
	p, clk := newPool(t, 1, 1)
	p.Report("zzz", quota(0))
	p.Report("zzz", nil)
	for _, id := range []string{"a", "b"} {
		if got := coolingFor(p, clk, id); got != 0 {
			t.Fatalf("%s cooling for %v", id, got)
		}
	}
}

func TestAvailabilityChangeResetsWRRState(t *testing.T) {
	p, clk := newPool(t, 1, 1, 1)
	p.Report("a", quota(10*time.Second))
	// b and c rotate while a cools, leaving b in debt and c in credit.
	if got := picks(t, p, 1); got != "b" {
		t.Fatalf("picks while a cools = %q, want b", got)
	}
	clk.Advance(10 * time.Second)
	// a returns: counters start from zero, so rotation is in pool order, not
	// biased toward c by the leftover credit.
	if got, want := picks(t, p, 6), "abcabc"; got != want {
		t.Fatalf("picks after a returned = %q, want %q", got, want)
	}
}

func TestAllCoolingPicksSoonestExpiry(t *testing.T) {
	p, _ := newPool(t, 1, 1, 1)
	p.Report("a", quota(30*time.Second))
	p.Report("b", quota(10*time.Second))
	p.Report("c", quota(20*time.Second))
	for range 3 {
		c, err := p.Pick(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if c.ID != "b" {
			t.Fatalf("picked %s, want b (soonest expiry)", c.ID)
		}
	}

	// Equal ends: pool order wins.
	p, _ = newPool(t, 1, 1, 1)
	for _, id := range []string{"c", "b", "a"} {
		p.Report(id, quota(15*time.Second))
	}
	if c, _ := p.Pick(t.Context()); c.ID != "a" {
		t.Fatalf("tie picked %s, want a", c.ID)
	}
}

func TestSingleCredentialStillServedWhileCooling(t *testing.T) {
	p, clk := newPool(t, 1)
	p.Report("a", quota(time.Minute))
	if got := coolingFor(p, clk, "a"); got == 0 {
		t.Fatal("credential should be cooling")
	}
	c, err := p.Pick(t.Context())
	if err != nil || c.ID != "a" {
		t.Fatalf("Pick = %v, %v; want a, nil (fail open)", c.ID, err)
	}
}

func TestStatesReportsCoolingAndNeverContainsSecret(t *testing.T) {
	p, clk := newPool(t, 2, 1)
	p.Report("a", quota(20*time.Second))
	st := p.States()
	if len(st) != 2 || st[0].ID != "a" || st[1].ID != "b" {
		t.Fatalf("states = %+v", st)
	}
	if want := clk.Now().Add(20 * time.Second); !st[0].CoolingUntil.Equal(want) {
		t.Errorf("CoolingUntil = %v, want %v", st[0].CoolingUntil, want)
	}
	if !st[1].CoolingUntil.IsZero() || st[0].Weight != 2 || st[0].Label != "label-a" {
		t.Errorf("states = %+v", st)
	}
	if s := fmt.Sprintf("%+v %#v %v", st, st, st); strings.Contains(s, secretText) {
		t.Fatalf("States leaked the secret: %s", s)
	}
	clk.Advance(20 * time.Second)
	if !p.States()[0].CoolingUntil.IsZero() {
		t.Error("CoolingUntil should be zero once the cooldown ended")
	}
}

func TestPoolLogsNeverContainSecret(t *testing.T) {
	var buf bytes.Buffer
	clk := newClock()
	log := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p := New(creds(1, 1), Options{Now: clk.Now, Logger: log, Provider: "mock"})

	bad := &gwerr.Error{Kind: gwerr.KindQuota, Status: 429, Message: "echoed prompt SENTINEL-BODY-1", Err: errors.New("cause SENTINEL-CAUSE-2")}
	p.Report("a", bad)
	out := buf.String()
	for _, want := range []string{"credential cooling down", `"credential_id":"a"`, `"label":"label-a"`, `"provider":"mock"`, `"kind":"quota"`, `"cooldown_ms":10000`, `"streak":1`} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %s: %s", want, out)
		}
	}
	for _, bad := range []string{secretText, "SENTINEL-BODY-1", "SENTINEL-CAUSE-2"} {
		if strings.Contains(out, bad) {
			t.Errorf("log leaked %q: %s", bad, out)
		}
	}

	// A burst inside the cooldown logs nothing more.
	before := buf.Len()
	p.Report("a", quota(0))
	if buf.Len() != before {
		t.Errorf("repeat 429 while cooling logged again: %s", buf.String()[before:])
	}
}

func TestConcurrentPickAndReport(t *testing.T) {
	p, clk := newPool(t, 3, 2, 1, 1)
	ids := map[string]bool{"a": true, "b": true, "c": true, "d": true}
	var wg sync.WaitGroup
	for g := range 32 {
		wg.Go(func() {
			for i := range 200 {
				c, err := p.Pick(context.Background())
				if err != nil || !ids[c.ID] {
					t.Errorf("Pick = %q, %v", c.ID, err)
					return
				}
				switch (g + i) % 7 {
				case 0:
					p.Report(c.ID, quota(0))
				case 1:
					p.Report(c.ID, nil)
				case 2:
					clk.Advance(time.Second)
				case 3:
					_ = p.States()
				}
			}
		})
	}
	wg.Wait()
}

func TestPoolCopiesInputSlice(t *testing.T) {
	in := creds(1, 1)
	p := New(in, Options{})
	in[0].ID, in[0].Weight = "zzz", 99
	in[1] = provider.Credential{}
	if got := picks(t, p, 4); got != "abab" {
		t.Fatalf("picks = %q, want abab", got)
	}
	if st := p.States(); st[0].ID != "a" || st[0].Weight != 1 {
		t.Fatalf("states = %+v", st)
	}
}
