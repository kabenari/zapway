package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/guardrails"
)

// Limits enforced by Parse.
const (
	MaxEntries    = 1024 // per list
	MaxPatternLen = 256  // bytes, per entry

	MaxRateLimit         = 1_000_000_000 // per minute, for rpm and tpm
	MaxOutputReservation = 1_000_000     // tokens
)

// Limits on what one request may ask for. Admit and the data plane reject
// anything above them.
const (
	MaxChoices      = 128       // n
	MaxOutputTokens = 1_000_000 // max_tokens, max_completion_tokens, max_output_tokens
)

// ErrInvalidBody marks a policy body that Parse rejects.
var ErrInvalidBody = errors.New("policy: invalid body")

// Body is the parsed form of one policy row. It holds only the fields this
// package interprets; other keys in the JSON are ignored.
type Body struct {
	// Allow lists model names (slug, alias or glob) the scope permits.
	// nil (field absent or null) = this scope says nothing; [] = allow nothing.
	Allow []string `json:"allow"`
	// Deny lists slug or glob patterns that are blocked absolutely (D5).
	Deny []string `json:"deny"`
	// RequiredMetadata lists x-gw-metadata keys that must be present and non-empty.
	RequiredMetadata []string `json:"required_metadata"`
	// RateLimits is nil when the scope says nothing.
	RateLimits *RateLimits `json:"rate_limits"`
	// BudgetEnforcement is "", "soft" or "strict". "" says nothing.
	BudgetEnforcement string `json:"budget_enforcement"`
	// DefaultOutputReservation (tokens) is nil when unset.
	DefaultOutputReservation *int `json:"default_output_reservation"`
	// Tracing switches the request log (bodies) on or off; nil says nothing.
	// The most specific scope that says wins.
	Tracing *bool `json:"tracing"`
	// ZeroRetention forbids keeping any content; nil says nothing. Any scope
	// that says true wins.
	ZeroRetention *bool `json:"zero_retention"`
	// Skills says whether the key may pay for skill runs; nil says nothing.
	// Any scope that says false wins.
	Skills *bool `json:"skills"`
	// UnlimitedBudget states that a key deliberately has no budget of its own.
	// It only counts towards completeness at key scope; it lifts no budget.
	UnlimitedBudget *bool `json:"unlimited_budget"`
	// ExtraFields lists request fields, beyond the gateway's known set, that
	// are forwarded to providers; "*" permits any. Read at key scope only.
	ExtraFields []string `json:"extra_fields"`
	// Guardrails are the content rules of this scope; every scope's apply.
	Guardrails []guardrails.Rule `json:"guardrails"`
}

// RateLimits are per-key limits: RPM and TPM per minute, MaxParallel on
// requests in flight. A nil field says nothing; 0 means no limit at this level
// and lifts nothing set at another.
type RateLimits struct{ RPM, TPM, MaxParallel *int64 }

// BodyError says which list entry of a body is invalid. Reason is a fixed
// category, never body text.
type BodyError struct {
	Field  string // JSON field name; "" when the body as a whole is invalid
	Index  int    // entry index, -1 when the whole field is at fault
	Reason string
}

// Error implements error. It never echoes body content.
func (e *BodyError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("policy: invalid body: %s", e.Reason)
	}
	if e.Index < 0 {
		return fmt.Sprintf("policy: invalid body: field %q: %s", e.Field, e.Reason)
	}
	return fmt.Sprintf("policy: invalid body: field %q entry %d: %s", e.Field, e.Index, e.Reason)
}

// Is reports whether target is ErrInvalidBody.
func (e *BodyError) Is(target error) bool { return target == ErrInvalidBody }

// Parse decodes a policy body. An empty body, whitespace or JSON null gives the
// zero Body. Anything but a JSON object is an error. Entries are validated
// (see the limits) and the error never echoes body content.
func Parse(raw json.RawMessage) (Body, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return Body{}, nil
	}
	if raw[0] != '{' {
		return Body{}, &BodyError{Index: -1, Reason: "body is not a JSON object"}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Body{}, &BodyError{Index: -1, Reason: "body is not valid JSON"}
	}
	var b Body
	for _, f := range []struct {
		name string
		dst  *[]string
	}{{"allow", &b.Allow}, {"deny", &b.Deny}, {"required_metadata", &b.RequiredMetadata}, {"extra_fields", &b.ExtraFields}} {
		v, ok := fields[f.name]
		if !ok {
			continue
		}
		list, err := parseList(f.name, v)
		if err != nil {
			return Body{}, err
		}
		*f.dst = list
	}
	if v, ok := fields["rate_limits"]; ok {
		rl, err := parseRateLimits(v)
		if err != nil {
			return Body{}, err
		}
		b.RateLimits = rl
	}
	if v, ok := fields["guardrails"]; ok {
		rules, err := guardrails.Parse(v)
		if err != nil {
			var ge *guardrails.Error
			if errors.As(err, &ge) {
				return Body{}, &BodyError{Field: "guardrails", Index: ge.Index, Reason: ge.Reason}
			}
			return Body{}, &BodyError{Field: "guardrails", Index: -1, Reason: "invalid"}
		}
		b.Guardrails = rules
	}
	if v, ok := fields["budget_enforcement"]; ok && !isNull(v) {
		var s string
		if err := json.Unmarshal(v, &s); err != nil || (s != string(EnforceSoft) && s != string(EnforceStrict)) {
			return Body{}, &BodyError{Field: "budget_enforcement", Index: -1, Reason: "must be \"soft\" or \"strict\""}
		}
		b.BudgetEnforcement = s
	}
	if v, ok := fields["default_output_reservation"]; ok && !isNull(v) {
		n, okInt := parseInt(v)
		if !okInt || n < 1 || n > MaxOutputReservation {
			return Body{}, &BodyError{Field: "default_output_reservation", Index: -1, Reason: "must be an integer in [1, MaxOutputReservation]"}
		}
		r := int(n)
		b.DefaultOutputReservation = &r
	}
	for _, f := range []struct {
		name string
		dst  **bool
	}{{"tracing", &b.Tracing}, {"zero_retention", &b.ZeroRetention}, {"unlimited_budget", &b.UnlimitedBudget},
		{"skills", &b.Skills}} {
		v, ok := fields[f.name]
		if !ok || isNull(v) {
			continue
		}
		var on bool
		if err := json.Unmarshal(v, &on); err != nil {
			return Body{}, &BodyError{Field: f.name, Index: -1, Reason: "must be true or false"}
		}
		*f.dst = &on
	}
	return b, nil
}

func isNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

// parseInt decodes a JSON integer. Floats, strings and anything else fail.
func parseInt(raw json.RawMessage) (int64, bool) {
	// json.Number would also accept a quoted number such as "12".
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] == '"' {
		return 0, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var n json.Number
	if err := dec.Decode(&n); err != nil {
		return 0, false
	}
	v, err := strconv.ParseInt(n.String(), 10, 64)
	return v, err == nil
}

// parseRateLimits decodes the rate_limits object. null gives nil.
func parseRateLimits(raw json.RawMessage) (*RateLimits, error) {
	if isNull(raw) {
		return nil, nil
	}
	bad := func(reason string) error { return &BodyError{Field: "rate_limits", Index: -1, Reason: reason} }
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, bad("not an object")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return nil, bad("not an object")
	}
	rl := &RateLimits{}
	for _, f := range []struct {
		name string
		dst  **int64
	}{{"rpm", &rl.RPM}, {"tpm", &rl.TPM}, {"max_parallel", &rl.MaxParallel}} {
		v, ok := m[f.name]
		if !ok || isNull(v) {
			continue
		}
		n, okInt := parseInt(v)
		if !okInt || n < 0 || n > MaxRateLimit {
			return nil, bad("rpm, tpm and max_parallel must be integers in [0, MaxRateLimit]")
		}
		*f.dst = &n
	}
	return rl, nil
}

// Validate is Parse for callers that only want the verdict.
func Validate(raw json.RawMessage) error {
	_, err := Parse(raw)
	return err
}

// parseList decodes one list field. JSON null gives nil; [] gives a non-nil
// empty slice.
func parseList(field string, raw json.RawMessage) ([]string, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, &BodyError{Field: field, Index: -1, Reason: "not an array of strings"}
	}
	if len(list) > MaxEntries {
		return nil, &BodyError{Field: field, Index: -1, Reason: "too many entries"}
	}
	if list == nil {
		list = []string{}
	}
	for i, s := range list {
		if reason := entryProblem(s); reason != "" {
			return nil, &BodyError{Field: field, Index: i, Reason: reason}
		}
	}
	return list, nil
}

// entryProblem returns a fixed category for an invalid entry, or "".
func entryProblem(s string) string {
	switch {
	case s == "":
		return "empty entry"
	case len(s) > MaxPatternLen:
		return "too long"
	case !utf8.ValidString(s):
		return "invalid UTF-8"
	case s[0] == ' ' || s[len(s)-1] == ' ':
		return "leading or trailing space"
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return "control character"
		}
	}
	return ""
}
