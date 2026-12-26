package policy

import (
	"log/slog"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// AdmitRequest is everything Admit needs. It holds no body text.
type AdmitRequest struct {
	Snap *snapshot.Snapshot
	Key  *snapshot.Key
	Eff  *Effective
	// Rates lists every candidate target's price; the reservation is priced at
	// the most expensive (D3). One entry until WI-16 resolves several.
	Rates           []pricing.Rates
	InputTokens     int // estimated prompt tokens (bytes / 3.5)
	RequestedOutput int // request's max_tokens / max_completion_tokens; 0 = unset
	ModelMaxOutput  int // catalogue Meta.MaxOutputTokens; 0 = unknown
	Choices         int // n; values below 1 count as 1
	// NoOutput marks a request that generates no completion tokens
	// (embeddings). The reservation is input tokens only: out is 0, no clamp
	// is ever returned, and in strict mode a reservation that does not fit is
	// rejected as a plain budget error (QuotaError with Strict false).
	NoOutput bool
}

// AdmitterOptions configure NewAdmitter.
type AdmitterOptions struct {
	Now           func() time.Time // default time.Now
	Writer        SpendWriter      // nil: spend stays in memory (tests, and NewHandler's default)
	FlushInterval time.Duration    // default 1s
	Logger        *slog.Logger     // default discard
}

// AdmitStats are cumulative counters, for the metrics exporter (WI-30).
type AdmitStats struct {
	Admitted, RejectedRate, RejectedBudget, FlushErrors int64
}

// Admitter enforces rate limits and budgets (D3). Admit, Settle and Release
// read and write memory only; one background flusher (see Start) is the only
// writer to the store.
type Admitter struct {
	now      func() time.Time
	writer   SpendWriter
	interval time.Duration
	log      *slog.Logger

	buckets sync.Map // key ID -> *keyBuckets
	led     *ledger
	slots   sync.Map // key ID -> *atomic.Int64, requests in flight

	admitted, rejectedRate, rejectedBudget, flushErrors atomic.Int64

	flushMu sync.Mutex // serialises Flush so a retry cannot overtake a newer write
	runMu   sync.Mutex // guards cancel and done
	cancel  func()
	done    chan struct{}
}

// NewAdmitter returns an Admitter. It starts nothing; call Start to persist
// spend.
func NewAdmitter(o AdmitterOptions) *Admitter {
	a := &Admitter{now: o.Now, writer: o.Writer, interval: o.FlushInterval, log: o.Logger, led: newLedger()}
	if a.now == nil {
		a.now = time.Now
	}
	if a.interval <= 0 {
		a.interval = time.Second
	}
	if a.log == nil {
		a.log = slog.New(slog.DiscardHandler)
	}
	return a
}

// Stats returns the cumulative counters.
func (a *Admitter) Stats() AdmitStats {
	return AdmitStats{
		Admitted: a.admitted.Load(), RejectedRate: a.rejectedRate.Load(),
		RejectedBudget: a.rejectedBudget.Load(), FlushErrors: a.flushErrors.Load(),
	}
}

// Acquire takes one of the key's parallel-request slots; limit 0 or less means
// no limit. The caller calls release once when the request ends. With no slot
// free it returns a *QuotaError of kind QuotaParallel. It reads only memory.
func (a *Admitter) Acquire(keyID string, limit int64) (release func(), err error) {
	if limit <= 0 {
		return func() {}, nil
	}
	v, ok := a.slots.Load(keyID)
	if !ok {
		v, _ = a.slots.LoadOrStore(keyID, new(atomic.Int64))
	}
	n := v.(*atomic.Int64)
	if n.Add(1) > limit {
		n.Add(-1)
		a.rejectedRate.Add(1)
		return nil, &QuotaError{Kind: QuotaParallel, RetryAfter: time.Second}
	}
	return sync.OnceFunc(func() { n.Add(-1) }), nil
}

// Ticket is one admitted request's reservation. Settle or Release exactly
// once; later calls are no-ops. A nil *Ticket is valid and does nothing.
type Ticket struct {
	a        *Admitter
	entries  []*budgetEntry
	resCost  int64
	rpm      *bucket // non-nil when an RPM token was taken
	tpm      *bucket // non-nil when TPM tokens were taken
	tpmTaken float64
	clamped  int
	done     atomic.Bool
}

// ClampedOutput is the per-choice output limit strict mode imposed, or 0 when
// the request's own limit stands.
func (t *Ticket) ClampedOutput() int {
	if t == nil {
		return 0
	}
	return t.clamped
}

// Settle charges actual usage: budgets get cost (nano-USD), the TPM bucket gets
// tokens, and the reservation is released. RPM is never refunded.
func (t *Ticket) Settle(tokens int, cost int64) {
	if t == nil || !t.done.CompareAndSwap(false, true) {
		return
	}
	now := t.a.now()
	cost = max(cost, 0)
	if len(t.entries) > 0 {
		t.a.led.mu.Lock()
		for _, e := range t.entries {
			e.reserved = max(e.reserved-t.resCost, 0)
			e.rollover(now)
			e.spent = satAdd(e.spent, cost)
			e.dirty = true
		}
		t.a.led.mu.Unlock()
	}
	if t.tpm != nil {
		used := float64(max(tokens, 0))
		switch {
		case used < t.tpmTaken:
			t.tpm.give(now, t.tpmTaken-used)
		case used > t.tpmTaken:
			t.tpm.debit(now, used-t.tpmTaken)
		}
	}
}

// Abandon ends a request that reached a provider and reported no usage: it
// refunds the budget reservation but keeps the RPM and TPM charge, so failing
// calls still count against the rate limits. It is a no-op after Settle or
// Release.
func (t *Ticket) Abandon() {
	if t == nil || !t.done.CompareAndSwap(false, true) {
		return
	}
	t.unreserve()
}

// unreserve returns the budget reservation.
func (t *Ticket) unreserve() {
	if len(t.entries) == 0 {
		return
	}
	t.a.led.mu.Lock()
	defer t.a.led.mu.Unlock()
	for _, e := range t.entries {
		e.reserved = max(e.reserved-t.resCost, 0)
	}
}

// Release cancels without spend: it refunds the budget reservation and the
// RPM and TPM tokens taken at admission. It is a no-op after Settle.
func (t *Ticket) Release() {
	if t == nil || !t.done.CompareAndSwap(false, true) {
		return
	}
	now := t.a.now()
	t.unreserve()
	if t.rpm != nil {
		t.rpm.give(now, 1)
	}
	if t.tpm != nil {
		t.tpm.give(now, t.tpmTaken)
	}
}

// maxCost prices a reservation at the most expensive rate.
func maxCost(rates []pricing.Rates, in, out int) int64 {
	var m int64
	for _, r := range rates {
		m = max(m, r.Cost(canonical.Usage{PromptTokens: in, CompletionTokens: out}))
	}
	return m
}

// Admit applies, in order: RPM, TPM, budgets. Any failure refunds what the
// earlier steps took and returns a *QuotaError, or ErrUnpriced when a budget
// applies to an unpriced target. Out-of-range Choices or RequestedOutput give
// ErrLimitOutOfRange before anything is taken. It reads only memory.
func (a *Admitter) Admit(req AdmitRequest) (*Ticket, error) {
	if req.Choices < 0 || req.Choices > MaxChoices || req.RequestedOutput < 0 || req.RequestedOutput > MaxOutputTokens {
		return nil, ErrLimitOutOfRange
	}
	now := a.now()
	eff := req.Eff
	if eff == nil {
		eff = Merge()
	}

	// Estimate (D3).
	in := max(req.InputTokens, 0)
	choices := max(req.Choices, 1)
	out := req.RequestedOutput
	if req.NoOutput {
		out = 0
	} else if out <= 0 {
		out = eff.DefaultOutputReservation()
		if req.ModelMaxOutput > 0 {
			out = min(out, req.ModelMaxOutput)
		}
	}
	resTokens := satAdd(int64(in), satMul(int64(out), int64(choices)))

	t := &Ticket{a: a}

	if limit := eff.RPM(); limit > 0 {
		kb := a.keyBuckets(req.Key.ID)
		b := kb.get(&kb.rpm, limit, now)
		if ok, wait := b.take(now, 1); !ok {
			a.rejectedRate.Add(1)
			return nil, &QuotaError{Kind: QuotaRPM, RetryAfter: retryAfter(wait)}
		}
		t.rpm = b
	}
	if limit := eff.TPM(); limit > 0 {
		kb := a.keyBuckets(req.Key.ID)
		b := kb.get(&kb.tpm, limit, now)
		amount := min(float64(resTokens), float64(limit))
		if ok, wait := b.take(now, amount); !ok {
			t.refundRPM(now)
			a.rejectedRate.Add(1)
			return nil, &QuotaError{Kind: QuotaTPM, RetryAfter: retryAfter(wait)}
		}
		t.tpm, t.tpmTaken = b, amount
	}

	clamp, err := a.reserve(t, req, eff, now, in, out, choices)
	if err != nil {
		t.refundRPM(now)
		if t.tpm != nil {
			t.tpm.give(now, t.tpmTaken)
		}
		a.rejectedBudget.Add(1)
		return nil, err
	}
	if clamp > 0 {
		t.clamped = clamp
		newTokens := satAdd(int64(in), satMul(int64(clamp), int64(choices)))
		if t.tpm != nil {
			if newTaken := min(float64(newTokens), t.tpm.capacityNow()); newTaken < t.tpmTaken {
				t.tpm.give(now, t.tpmTaken-newTaken)
				t.tpmTaken = newTaken
			}
		}
	}
	a.admitted.Add(1)
	return t, nil
}

func (t *Ticket) refundRPM(now time.Time) {
	if t.rpm != nil {
		t.rpm.give(now, 1)
		t.rpm = nil
	}
}

func (a *Admitter) keyBuckets(keyID string) *keyBuckets {
	if v, ok := a.buckets.Load(keyID); ok {
		return v.(*keyBuckets)
	}
	v, _ := a.buckets.LoadOrStore(keyID, &keyBuckets{})
	return v.(*keyBuckets)
}

// capacityNow returns the bucket capacity.
func (b *bucket) capacityNow() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.capacity
}

// reserve is the budget step. Under the ledger mutex it checks every entry of
// key, team and org, and charges the reservation to all of them, so concurrent
// requests see each other's reservations. It returns the strict-mode output
// clamp (0 when none) and fills t.entries and t.resCost.
func (a *Admitter) reserve(t *Ticket, req AdmitRequest, eff *Effective, now time.Time, in, out, choices int) (clamp int, err error) {
	if req.Snap == nil { // no snapshot, no budgets: only rate limits apply
		return 0, nil
	}
	l := a.led
	l.mu.Lock()
	defer l.mu.Unlock()

	var buf [12]*budgetEntry // 3 scopes x 4 periods
	es := buf[:0]
	es = append(es, l.scopeEntries(req.Snap, ledgerKey{store.ScopeKey, req.Key.ID}, now)...)
	if req.Key.TeamID != "" {
		es = append(es, l.scopeEntries(req.Snap, ledgerKey{store.ScopeTeam, req.Key.TeamID}, now)...)
	}
	es = append(es, l.scopeEntries(req.Snap, ledgerKey{store.ScopeOrg, req.Key.OrgID}, now)...)
	if len(es) == 0 {
		return 0, nil
	}
	// An unpriced target would cost 0 and pass any budget. No rates at all is
	// the same thing.
	if len(req.Rates) == 0 || slices.ContainsFunc(req.Rates, func(r pricing.Rates) bool { return !r.Priced() }) {
		return 0, ErrUnpriced
	}
	for _, e := range es {
		e.rollover(now)
	}

	cost := func(o int) int64 {
		return maxCost(req.Rates, in, int(min(satMul(int64(o), int64(choices)), math.MaxInt)))
	}
	resCost := cost(out)

	if eff.Enforcement() == EnforceStrict {
		room := es[0].avail()
		for _, e := range es[1:] {
			room = min(room, e.avail())
		}
		if resCost >= room && req.NoOutput { // nothing to clamp: reject plainly
			bad := es[0]
			for _, e := range es {
				if e.avail() <= resCost {
					bad = e
					break
				}
			}
			return 0, &QuotaError{Kind: QuotaBudget, Scope: bad.scope, Period: bad.period}
		}
		if resCost >= room { // the whole reservation does not fit
			best := 0
			if cost(0) < room {
				lo, hi := 0, out // lo fits, hi does not
				for hi-lo > 1 {
					if mid := lo + (hi-lo)/2; cost(mid) < room {
						lo = mid
					} else {
						hi = mid
					}
				}
				best = lo
			}
			if best < StrictMinOutput {
				floor := cost(StrictMinOutput)
				bad := es[0]
				for _, e := range es {
					if e.avail() <= floor {
						bad = e
						break
					}
				}
				return 0, &QuotaError{Kind: QuotaBudget, Scope: bad.scope, Period: bad.period, MaxOutput: best, Strict: true}
			}
			clamp, resCost = best, cost(best)
		}
	} else {
		for _, e := range es {
			if e.avail() <= 0 {
				return 0, &QuotaError{Kind: QuotaBudget, Scope: e.scope, Period: e.period}
			}
		}
	}

	for _, e := range es {
		e.reserved = satAdd(e.reserved, resCost)
	}
	t.entries, t.resCost = slices.Clone(es), resCost
	return clamp, nil
}
