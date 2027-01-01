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
	Rates []pricing.Rates
	// Providers is the provider id of each entry of Rates. Budgets limited to a
	// provider need it; without it they apply to no target.
	Providers       []string
	InputTokens     int // estimated prompt tokens (bytes / 3.5)
	RequestedOutput int // request's max_tokens / max_completion_tokens; 0 = unset
	ModelMaxOutput  int // catalogue Meta.MaxOutputTokens; 0 = unknown
	Choices         int // n; values below 1 count as 1
	// NoOutput marks a request that generates no completion tokens
	// (embeddings). The reservation is input tokens only: out is 0, no clamp
	// is ever returned, and in strict mode a reservation that does not fit is
	// rejected as a plain budget error (QuotaError with Strict false).
	NoOutput bool
	// BudgetOnly takes a budget reservation without any rate-limit token: a
	// queued job's reservation taken again after a restart (WI-61).
	BudgetOnly bool
	// RateOnly takes the rate-limit tokens and no budget reservation: a request
	// that spends no money, such as an MCP tool call (WI-63).
	RateOnly bool
	// Unit says how the request is metered; the zero value is tokens. It
	// decides which price a budget needs.
	Unit pricing.Unit
	// Characters and AudioMillis are what an audio request is estimated to use.
	Characters  int
	AudioMillis int64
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
	prov    providerTracker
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
	entries  []heldBudget
	served   string   // provider that served; see Served
	spent    []string // providers dropped because their budget is used up
	rpm      *bucket  // non-nil when an RPM token was taken
	tpm      *bucket  // non-nil when TPM tokens were taken
	tpmTaken float64
	clamped  int
	// est is what the request is expected to use, for provider limits.
	est  canonical.Usage
	done atomic.Bool
}

// Estimate is the usage admission expects of one upstream call: the estimated
// input and the output limit (D3).
func (t *Ticket) Estimate() canonical.Usage {
	if t == nil {
		return canonical.Usage{}
	}
	return t.est
}

// Served names the provider that served the request, so Settle charges the
// budgets limited to it. Call it before Settle, from the same goroutine.
func (t *Ticket) Served(providerID string) {
	if t != nil {
		t.served = providerID
	}
}

// SpentProviders lists the providers of AdmitRequest.Providers whose budget
// cannot take this request. The caller must not send it to them.
func (t *Ticket) SpentProviders() []string {
	if t == nil {
		return nil
	}
	return t.spent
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
		for _, h := range t.entries {
			h.e.reserved = max(h.e.reserved-h.res, 0)
			// A budget limited to another provider is not charged.
			if h.provider != "" && h.provider != t.served {
				continue
			}
			h.e.rollover(now)
			h.e.spent = satAdd(h.e.spent, cost)
			h.e.dirty = true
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
	for _, h := range t.entries {
		h.e.reserved = max(h.e.reserved-h.res, 0)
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

	if limit := eff.RPM(); limit > 0 && !req.BudgetOnly {
		kb := a.keyBuckets(req.Key.ID)
		b := kb.get(&kb.rpm, limit, now)
		if ok, wait := b.take(now, 1); !ok {
			a.rejectedRate.Add(1)
			return nil, &QuotaError{Kind: QuotaRPM, RetryAfter: retryAfter(wait)}
		}
		t.rpm = b
	}
	if limit := eff.TPM(); limit > 0 && !req.BudgetOnly {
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

	var clamp int
	var err error
	if !req.RateOnly {
		clamp, err = a.reserve(t, req, eff, now, in, out, choices)
	}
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
	perChoice := out
	if clamp > 0 {
		perChoice = clamp
	}
	completion := int(min(satMul(int64(perChoice), int64(choices)), math.MaxInt))
	t.est = canonical.Usage{PromptTokens: in, CompletionTokens: completion,
		TotalTokens: int(min(satAdd(int64(in), int64(completion)), math.MaxInt)),
		Characters:  req.Characters, AudioMillis: req.AudioMillis}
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

// heldBudget is one budget a request draws on and what it reserved there.
type heldBudget struct {
	e        *budgetEntry
	provider string // "" counts every provider
	res      int64
}

// maxOutput is the largest output, up to out, whose cost stays below the
// budget's balance.
func (h heldBudget) maxOutput(cost func(provider string, o int) int64, out int) int {
	room := h.e.avail()
	switch {
	case cost(h.provider, out) < room:
		return out
	case cost(h.provider, 0) >= room:
		return 0
	}
	lo, hi := 0, out // lo fits, hi does not
	for hi-lo > 1 {
		if mid := lo + (hi-lo)/2; cost(h.provider, mid) < room {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// reserve is the budget step. Under the ledger mutex it checks every entry of
// key, shared, team, service account and org, and charges the reservation to
// all of them, so concurrent requests see each other's reservations. A budget
// limited to a provider covers that provider's targets only; a provider whose
// budget cannot take the request is dropped while another target remains. It
// returns the strict-mode output clamp (0 when none) and fills t.entries and
// t.spent.
func (a *Admitter) reserve(t *Ticket, req AdmitRequest, eff *Effective, now time.Time, in, out, choices int) (clamp int, err error) {
	if req.Snap == nil { // no snapshot, no budgets: only rate limits apply
		return 0, nil
	}
	providerOf := func(i int) string {
		if i < len(req.Providers) {
			return req.Providers[i]
		}
		return ""
	}
	l := a.led
	l.mu.Lock()
	defer l.mu.Unlock()

	var buf [16]heldBudget // usually enough; grows when a key has many budgets
	es := buf[:0]
	add := func(scope store.ScopeType, id, provider string) {
		for _, e := range l.scopeEntries(req.Snap, ledgerKey{scope, id}, now) {
			es = append(es, heldBudget{e: e, provider: provider})
		}
	}
	add(store.ScopeKey, req.Key.ID, "")
	for _, b := range req.Snap.SharedBudgets(req.Key.ID) {
		// A provider budget matters only when the request can reach it.
		if b.ProviderID == "" || slices.Contains(req.Providers, b.ProviderID) {
			add(store.ScopeShared, b.ID, b.ProviderID)
		}
	}
	if req.Key.TeamID != "" {
		add(store.ScopeTeam, req.Key.TeamID, "")
	}
	if req.Key.ServiceAccountID != "" {
		add(store.ScopeServiceAccount, req.Key.ServiceAccountID, "")
	}
	add(store.ScopeOrg, req.Key.OrgID, "")
	if len(es) == 0 {
		return 0, nil
	}
	// An unpriced target would cost 0 and pass any budget. No rates at all is
	// the same thing.
	if len(req.Rates) == 0 {
		return 0, ErrUnpriced
	}
	for _, h := range es {
		for i, r := range req.Rates {
			if (h.provider == "" || h.provider == providerOf(i)) && !r.PricedFor(req.Unit) {
				return 0, ErrUnpriced
			}
		}
		h.e.rollover(now)
	}

	strict := eff.Enforcement() == EnforceStrict
	var dropped []string
	// cost is the most expensive target the budget covers, among those still
	// allowed.
	cost := func(provider string, o int) int64 {
		tokens := int(min(satMul(int64(o), int64(choices)), math.MaxInt))
		var m int64
		for i, r := range req.Rates {
			p := providerOf(i)
			if (provider != "" && provider != p) || slices.Contains(dropped, p) {
				continue
			}
			m = max(m, r.Cost(canonical.Usage{PromptTokens: in, CompletionTokens: tokens,
				Characters: req.Characters, AudioMillis: req.AudioMillis}))
		}
		return m
	}
	dropped = spentProviders(es, req, cost, out, strict)
	t.spent = dropped
	for _, h := range es {
		if slices.Contains(dropped, h.provider) {
			h.e.refused = true
		}
	}
	es = slices.DeleteFunc(es, func(h heldBudget) bool { return slices.Contains(dropped, h.provider) })

	refuse := func(bad heldBudget) *QuotaError {
		bad.e.refused = true
		return &QuotaError{Kind: QuotaBudget, Scope: bad.e.scope, Period: bad.e.period}
	}
	// firstShort names the first budget that cannot pay for o output tokens.
	firstShort := func(o int) heldBudget {
		for _, h := range es {
			if h.e.avail() <= cost(h.provider, o) {
				return h
			}
		}
		return es[0]
	}
	final := out
	switch {
	case !strict:
		for _, h := range es {
			if h.e.avail() <= 0 {
				return 0, refuse(h)
			}
		}
	case req.NoOutput: // nothing to clamp: reject plainly
		for _, h := range es {
			if cost(h.provider, out) >= h.e.avail() {
				return 0, refuse(h)
			}
		}
	default:
		fits := true
		best := out
		for _, h := range es {
			if cost(h.provider, out) >= h.e.avail() {
				fits = false
				best = min(best, h.maxOutput(cost, out))
			}
		}
		if !fits { // the whole reservation does not fit
			if best < StrictMinOutput {
				qe := refuse(firstShort(StrictMinOutput))
				qe.MaxOutput, qe.Strict = best, true
				return 0, qe
			}
			clamp, final = best, best
		}
	}

	for i := range es {
		es[i].res = cost(es[i].provider, final)
		es[i].e.reserved = satAdd(es[i].e.reserved, es[i].res)
	}
	t.entries = slices.Clone(es)
	return clamp, nil
}

// spentProviders returns the providers whose budget cannot take this request,
// as long as another target remains; otherwise none, so the budget check
// refuses the request and names the budget. In strict mode a provider whose
// budget only fits a clamped output is dropped too, when another target fits
// the whole reservation.
func spentProviders(es []heldBudget, req AdmitRequest, cost func(string, int) int64, out int, strict bool) []string {
	const (
		fitsWhole   = iota // the whole reservation
		fitsClamped        // strict: at least StrictMinOutput
		spent
	)
	var state map[string]int
	for _, h := range es {
		if h.provider == "" {
			continue
		}
		s := fitsWhole
		switch room := h.e.avail(); {
		case !strict:
			if room <= 0 {
				s = spent
			}
		case cost(h.provider, out) < room:
		case !req.NoOutput && out > StrictMinOutput && cost(h.provider, StrictMinOutput) < room:
			s = fitsClamped
		default:
			s = spent
		}
		if state == nil {
			state = map[string]int{}
		}
		state[h.provider] = max(state[h.provider], s)
	}
	if state == nil {
		return nil
	}
	best := spent
	for _, p := range req.Providers {
		best = min(best, state[p]) // a provider without a budget is fitsWhole
	}
	if best == spent {
		return nil
	}
	var drop []string
	for p, s := range state {
		if s > best {
			drop = append(drop, p)
		}
	}
	slices.Sort(drop)
	return drop
}
