package policy

import (
	"sync"
	"time"
)

// bucket is a token bucket that refills limit tokens per minute up to a
// capacity of limit, which is exactly one minute of the limit. Unlike
// golang.org/x/time/rate it can refund (give) and force-debit (debit) after
// the fact, which TPM settlement needs. It is safe for concurrent use; the
// clock is passed in so tests control it.
type bucket struct {
	mu       sync.Mutex
	limit    int64
	capacity float64
	perNano  float64 // tokens per nanosecond: limit / 60e9
	level    float64
	last     time.Time
}

const nanosPerMinute = float64(time.Minute)

// newBucket returns a bucket for limit tokens per minute, starting full.
func newBucket(limit int64, now time.Time) *bucket {
	b := &bucket{last: now}
	b.set(limit)
	b.level = b.capacity
	return b
}

func (b *bucket) set(limit int64) {
	b.limit = limit
	b.capacity = float64(limit)
	b.perNano = float64(limit) / nanosPerMinute
}

// refill adds the tokens earned since the last call. A clock that moves
// backwards adds nothing and does not rewind last.
func (b *bucket) refill(now time.Time) {
	if !now.After(b.last) {
		return
	}
	b.level = min(b.capacity, b.level+float64(now.Sub(b.last))*b.perNano)
	b.last = now
}

// configure changes the limit. Lowering it clamps the level to the new
// capacity; raising it adds the extra capacity to the level.
func (b *bucket) configure(limit int64, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if limit == b.limit {
		return
	}
	b.refill(now)
	delta := float64(limit) - b.capacity
	b.set(limit)
	if delta > 0 {
		b.level += delta
	}
	b.level = min(b.level, b.capacity)
}

// take refills, then removes n tokens if the level allows. On failure wait is
// the time until n tokens exist.
func (b *bucket) take(now time.Time, n float64) (ok bool, wait time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(now)
	if b.level >= n {
		b.level -= n
		return true, 0
	}
	if b.perNano <= 0 {
		return false, time.Minute
	}
	return false, time.Duration((n - b.level) / b.perNano)
}

// give refunds n tokens, capped at capacity.
func (b *bucket) give(now time.Time, n float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(now)
	b.level = min(b.capacity, b.level+n)
}

// debit removes n tokens whether or not they exist. The level floors at
// -capacity, so one outlier costs at most two minutes of lockout.
func (b *bucket) debit(now time.Time, n float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(now)
	b.level = max(-b.capacity, b.level-n)
}

// keyBuckets holds one key's lazily created RPM and TPM buckets.
type keyBuckets struct {
	mu       sync.Mutex
	rpm, tpm *bucket
}

// get returns the bucket in slot for limit, creating it or applying a changed
// limit. limit must be above 0.
func (kb *keyBuckets) get(slot **bucket, limit int64, now time.Time) *bucket {
	kb.mu.Lock()
	b := *slot
	if b == nil {
		b = newBucket(limit, now)
		*slot = b
	}
	kb.mu.Unlock()
	b.configure(limit, now)
	return b
}

// retryAfter rounds wait up to whole seconds, minimum 1.
func retryAfter(wait time.Duration) time.Duration {
	secs := (wait + time.Second - 1) / time.Second
	return max(secs, 1) * time.Second
}
