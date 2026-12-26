package pricing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
)

// maxUSDPerMtok bounds every price in USD per 1M tokens.
const maxUSDPerMtok = 1_000_000

// Keys allowed in a models.pricing_override JSON object.
const (
	keyInput  = "input_per_mtok"
	keyOutput = "output_per_mtok"
	keyCached = "cached_input_per_mtok"
	keyMinute = "per_minute"
	keyMChar  = "per_million_characters"
)

// usdToNano converts USD per Mtok to nano-USD per Mtok.
func usdToNano(usd float64) int64 { return int64(math.Round(usd * 1e9)) }

// checkUSD reports why usd is not an acceptable price, or "".
func checkUSD(usd float64) string {
	switch {
	case math.IsNaN(usd) || math.IsInf(usd, 0):
		return "must be a finite number"
	case usd < 0:
		return "must not be negative"
	case usd > maxUSDPerMtok:
		return "is above the maximum"
	}
	return ""
}

// ParseModelOverride parses a models.pricing_override JSON object.
// Allowed keys: input_per_mtok, output_per_mtok, cached_input_per_mtok (USD per
// Mtok), per_minute (USD per minute of audio) and per_million_characters (USD
// per 1M characters), all numbers. {} is valid and means "no override". Unknown keys, non-numbers,
// negatives, NaN, Inf and values above 1e6 are errors that name the key and
// never echo the value.
func ParseModelOverride(raw json.RawMessage) (Rates, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return Rates{}, fmt.Errorf("%w: pricing_override must be a JSON object", ErrInvalid)
	}
	var r Rates
	for k, v := range m {
		var dst *int64
		var flag uint8
		switch k {
		case keyInput:
			dst, flag = &r.Input, setInput
		case keyOutput:
			dst, flag = &r.Output, setOutput
		case keyCached:
			dst, flag = &r.CachedInput, setCached
		case keyMinute:
			dst, flag = &r.PerMinute, setMinute
		case keyMChar:
			dst, flag = &r.PerMChar, setChar
		default:
			return Rates{}, fmt.Errorf("%w: pricing_override has an unknown key", ErrInvalid)
		}
		v = bytes.TrimSpace(v)
		if len(v) == 0 || v[0] == '"' || v[0] == 't' || v[0] == 'f' || v[0] == 'n' || v[0] == '[' || v[0] == '{' {
			return Rates{}, fmt.Errorf("%w: %s must be a number", ErrInvalid, k)
		}
		var f float64
		if err := json.Unmarshal(v, &f); err != nil {
			return Rates{}, fmt.Errorf("%w: %s must be a number", ErrInvalid, k)
		}
		if why := checkUSD(f); why != "" {
			return Rates{}, fmt.Errorf("%w: %s %s", ErrInvalid, k, why)
		}
		*dst = usdToNano(f)
		r.set |= flag
	}
	if r.set&setCached != 0 && r.set&setInput != 0 && r.CachedInput > r.Input {
		return Rates{}, fmt.Errorf("%w: %s must not exceed %s", ErrInvalid, keyCached, keyInput)
	}
	return r, nil
}
