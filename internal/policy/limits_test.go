package policy

import (
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func near(t *testing.T, what string, got, want, tol time.Duration) {
	t.Helper()
	if d := got - want; d < -tol || d > tol {
		t.Errorf("%s = %v, want %v ± %v", what, got, want, tol)
	}
}

func TestBucket(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("take until empty then fail with the refill wait", func(t *testing.T) {
		b := newBucket(60, t0) // 1 token per second
		for i := range 60 {
			if ok, _ := b.take(t0, 1); !ok {
				t.Fatalf("take %d failed on a full bucket", i)
			}
		}
		ok, wait := b.take(t0, 1)
		if ok {
			t.Fatal("take on an empty bucket succeeded")
		}
		near(t, "wait", wait, time.Second, time.Millisecond)
		ok, wait = b.take(t0, 10)
		if ok {
			t.Fatal("take(10) on an empty bucket succeeded")
		}
		near(t, "wait for 10", wait, 10*time.Second, time.Millisecond)
	})

	t.Run("refill is proportional to elapsed time", func(t *testing.T) {
		b := newBucket(60, t0)
		b.take(t0, 60)
		if ok, _ := b.take(t0.Add(500*time.Millisecond), 1); ok {
			t.Error("half a second must not yield a token")
		}
		if ok, _ := b.take(t0.Add(1001*time.Millisecond), 1); !ok {
			t.Error("a token must exist after one second")
		}
	})

	t.Run("a backwards clock adds nothing", func(t *testing.T) {
		b := newBucket(60, t0)
		b.take(t0, 60)
		if ok, _ := b.take(t0.Add(-time.Hour), 1); ok {
			t.Error("a backwards clock refilled the bucket")
		}
	})

	t.Run("give caps at capacity", func(t *testing.T) {
		b := newBucket(10, t0)
		b.give(t0, 1000)
		if ok, _ := b.take(t0, 10); !ok {
			t.Fatal("full bucket must serve its capacity")
		}
		if ok, _ := b.take(t0, 1); ok {
			t.Error("give raised the level above capacity")
		}
	})

	t.Run("debit goes negative and floors at minus capacity", func(t *testing.T) {
		b := newBucket(60, t0)
		b.debit(t0, 1_000_000)
		// Level is -60: 120 tokens from usable, i.e. two minutes at 1/s.
		_, wait := b.take(t0, 1)
		near(t, "wait after floor", wait, 61*time.Second, time.Second)
	})

	t.Run("configure lowering clamps and raising adds headroom", func(t *testing.T) {
		b := newBucket(100, t0)
		b.configure(10, t0)
		if ok, _ := b.take(t0, 10); !ok {
			t.Fatal("clamped bucket must still hold its new capacity")
		}
		if ok, _ := b.take(t0, 1); ok {
			t.Error("lowering the limit left the level above the new capacity")
		}
		b.configure(110, t0) // +100 headroom
		if ok, _ := b.take(t0, 100); !ok {
			t.Error("raising the limit did not add headroom")
		}
	})
}

func TestNextReset(t *testing.T) {
	d := func(y int, m time.Month, day, h int) time.Time { return time.Date(y, m, day, h, 0, 0, 0, time.UTC) }
	tests := []struct {
		name string
		p    store.Period
		now  time.Time
		want time.Time
	}{
		{"daily", store.PeriodDaily, d(2026, 6, 15, 12), d(2026, 6, 16, 0)},
		{"daily at midnight moves a full day", store.PeriodDaily, d(2026, 6, 15, 0), d(2026, 6, 16, 0)},
		{"daily month end", store.PeriodDaily, d(2026, 6, 30, 23), d(2026, 7, 1, 0)},
		{"weekly from Sunday gives the next day", store.PeriodWeekly, d(2026, 6, 14, 9), d(2026, 6, 15, 0)},
		{"weekly from Monday gives the following Monday", store.PeriodWeekly, d(2026, 6, 15, 0), d(2026, 6, 22, 0)},
		{"weekly from Wednesday", store.PeriodWeekly, d(2026, 6, 17, 5), d(2026, 6, 22, 0)},
		{"monthly", store.PeriodMonthly, d(2026, 6, 15, 12), d(2026, 7, 1, 0)},
		{"monthly from the 31st", store.PeriodMonthly, d(2026, 7, 31, 12), d(2026, 8, 1, 0)},
		{"monthly from December", store.PeriodMonthly, d(2026, 12, 20, 0), d(2027, 1, 1, 0)},
		{"non-UTC input is converted", store.PeriodDaily, time.Date(2026, 6, 15, 23, 0, 0, 0, time.FixedZone("x", -5*3600)), d(2026, 6, 17, 0)}, // 04:00 UTC on the 16th
		{"total never resets", store.PeriodTotal, d(2026, 6, 15, 12), time.Time{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextReset(tc.p, tc.now); !got.Equal(tc.want) {
				t.Errorf("nextReset = %v, want %v", got, tc.want)
			}
		})
	}
}
