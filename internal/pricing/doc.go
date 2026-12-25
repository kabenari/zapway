// Package pricing prices requests. It holds the model catalogue shipped in the
// binary, merges operator overrides on top of it and turns token usage into
// cost.
//
// Money is nano-USD (1e-9 USD) as int64. A rate is nano-USD per 1,000,000
// tokens, so $2.50 per Mtok is 2_500_000_000.
//
// Prices come from three layers, lowest to highest, merged per field:
//
//  1. the embedded catalogue (configs/pricing.yaml, replaced on upgrade);
//  2. the operator override file (outside the binary, survives upgrade);
//  3. the model's pricing_override in the config store (carried by the snapshot).
//
// A model is priced only when both its input and output rates are set. An
// explicit zero is a price (a free model); an unset rate is not.
package pricing
