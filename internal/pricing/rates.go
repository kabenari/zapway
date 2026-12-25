package pricing

import (
	"math"
	"math/bits"
	"strconv"

	"github.com/zapway/zapway/internal/canonical"
)

// perMtok is the token count a rate is quoted for.
const perMtok = 1_000_000

// Which rate fields are set.
const (
	setInput uint8 = 1 << iota
	setOutput
	setCached
)

// Rates are one model's prices in nano-USD per 1M tokens. The zero value is
// "no price". Build one with NewRates or ParseModelOverride.
type Rates struct {
	Input, Output, CachedInput int64
	set                        uint8 // which of the three fields are set
}

// NewRates returns Rates with the input and output prices set.
func NewRates(input, output int64) Rates {
	return Rates{Input: input, Output: output, set: setInput | setOutput}
}

// WithCachedInput returns r with the cached-input price set to n.
func (r Rates) WithCachedInput(n int64) Rates {
	r.CachedInput = n
	r.set |= setCached
	return r
}

// Priced reports whether both the input and the output price are set.
func (r Rates) Priced() bool { return r.set&(setInput|setOutput) == setInput|setOutput }

// Cost returns the cost of u in nano-USD, rounded half up once over the whole
// sum. It is 0 when r is not Priced, and saturates at math.MaxInt64.
//
// CachedTokens is a subset of PromptTokens (OpenAI semantics). The cached
// price defaults to the input price when unset. Reasoning tokens are assumed
// to be inside CompletionTokens.
func (r Rates) Cost(u canonical.Usage) int64 {
	if !r.Priced() {
		return 0
	}
	prompt := max(int64(u.PromptTokens), 0)
	cached := min(max(int64(u.CachedTokens), 0), prompt)
	uncached := prompt - cached
	out := max(int64(u.CompletionTokens), 0)
	cachedRate := r.Input
	if r.set&setCached != 0 {
		cachedRate = r.CachedInput
	}

	// Every operand below is clamped to >= 0, so the uint64 conversions are exact.
	hi, lo := bits.Mul64(uint64(uncached), uint64(max(r.Input, 0))) //nolint:gosec // G115: uncached >= 0 by construction
	h2, l2 := bits.Mul64(uint64(cached), uint64(max(cachedRate, 0)))
	hi, lo = add128(hi, lo, h2, l2)
	h3, l3 := bits.Mul64(uint64(out), uint64(max(r.Output, 0)))
	hi, lo = add128(hi, lo, h3, l3)

	// Round half up: add perMtok/2 before the single division.
	hi, lo = add128(hi, lo, 0, perMtok/2)
	if hi >= perMtok { // the quotient would not fit in 64 bits
		return math.MaxInt64
	}
	q, _ := bits.Div64(hi, lo, perMtok)
	if q > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(q)
}

// add128 adds two 128-bit values, saturating at the maximum.
func add128(h1, l1, h2, l2 uint64) (hi, lo uint64) {
	lo, c := bits.Add64(l1, l2, 0)
	hi, c2 := bits.Add64(h1, h2, c)
	if c2 != 0 {
		return math.MaxUint64, math.MaxUint64
	}
	return hi, lo
}

// Merge returns base with every field set in over replaced by over's value.
func Merge(base, over Rates) Rates {
	if over.set&setInput != 0 {
		base.Input = over.Input
	}
	if over.set&setOutput != 0 {
		base.Output = over.Output
	}
	if over.set&setCached != 0 {
		base.CachedInput = over.CachedInput
	}
	base.set |= over.set
	return base
}

// FormatUSD formats nano-USD as dollars with nine decimals. Negative values
// print as zero.
func FormatUSD(nano int64) string {
	if nano < 0 {
		nano = 0
	}
	whole, frac := nano/1_000_000_000, nano%1_000_000_000
	f := strconv.FormatInt(frac, 10)
	for len(f) < 9 {
		f = "0" + f
	}
	return strconv.FormatInt(whole, 10) + "." + f
}
