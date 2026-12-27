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
	setMinute
	setChar
)

// Unit is how a request is metered, which decides what "priced" means for it.
type Unit uint8

// Units.
const (
	// UnitTokens is chat, embeddings and decisions.
	UnitTokens Unit = iota
	// UnitSpeech is text to speech: priced per character. A token price alone
	// is not enough, because no provider reports the audio tokens it produced.
	UnitSpeech
	// UnitTranscription is speech to text: priced per minute of audio, or per
	// token.
	UnitTranscription
)

// Rates are one model's prices in nano-USD per 1M tokens, per minute of audio
// and per 1M characters. The zero value is "no price". Build one with NewRates
// or ParseModelOverride.
type Rates struct {
	Input, Output, CachedInput int64
	PerMinute, PerMChar        int64
	set                        uint8 // which fields are set
}

// WithPerMinute returns r with the price per minute of audio set to n.
func (r Rates) WithPerMinute(n int64) Rates {
	r.PerMinute = n
	r.set |= setMinute
	return r
}

// WithPerMChar returns r with the price per 1M characters set to n.
func (r Rates) WithPerMChar(n int64) Rates {
	r.PerMChar = n
	r.set |= setChar
	return r
}

// PricedFor reports whether a request metered in u has a price.
func (r Rates) PricedFor(u Unit) bool {
	switch u {
	case UnitSpeech:
		return r.set&setChar != 0
	case UnitTranscription:
		return r.set&setMinute != 0 || r.Priced()
	}
	return r.Priced()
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
// sum. It saturates at math.MaxInt64. Characters are charged at PerMChar and
// audio at PerMinute when those are set; otherwise the tokens are charged, and
// the cost is 0 when r is not Priced.
//
// CachedTokens is a subset of PromptTokens (OpenAI semantics). The cached
// price defaults to the input price when unset. Reasoning tokens are assumed
// to be inside CompletionTokens.
func (r Rates) Cost(u canonical.Usage) int64 {
	if u.Characters > 0 && r.set&setChar != 0 {
		return perUnit(int64(u.Characters), r.PerMChar, perMtok)
	}
	if u.AudioMillis > 0 && r.set&setMinute != 0 {
		return perUnit(u.AudioMillis, r.PerMinute, 60_000)
	}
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

// perUnit returns n*price/per rounded half up, saturating at math.MaxInt64.
func perUnit(n, price, per int64) int64 {
	hi, lo := bits.Mul64(uint64(max(n, 0)), uint64(max(price, 0)))
	hi, lo = add128(hi, lo, 0, uint64(per/2)) //nolint:gosec // G115: per is a positive constant
	if hi >= uint64(per) {                    //nolint:gosec // G115
		return math.MaxInt64
	}
	q, _ := bits.Div64(hi, lo, uint64(per)) //nolint:gosec // G115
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
	if over.set&setMinute != 0 {
		base.PerMinute = over.PerMinute
	}
	if over.set&setChar != 0 {
		base.PerMChar = over.PerMChar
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
