// Package guardrails checks what goes to a provider and what comes back: rules
// that block, redact or audit what they find (D4).
// It is pure: no I/O and no logging, and nothing it reports holds matched text.
package guardrails

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Action is what a rule does when it matches.
type Action string

// Actions. A block on a streamed reply terminates the stream.
const (
	Block  Action = "block"
	Redact Action = "redact"
	Audit  Action = "audit"
)

// Limits enforced by Parse.
const (
	MaxRules       = 32 // per policy body
	maxPattern     = 512
	maxWords       = 1000
	maxWordLen     = 256
	maxTokensLimit = 10_000_000
)

const (
	typeRegex     = "regex"
	typePII       = "pii"
	typeWords     = "blocked_words"
	typeMaxTokens = "max_tokens"
	typeSecrets   = "secrets"
	typeInjection = "prompt_injection"
	typeCode      = "code"
	typeLinks     = "links"
	typeJSON      = "json"
)

// Rule is one compiled guardrail. It is immutable.
type Rule struct {
	// ID names the rule in verdicts, for example "key/pii#0".
	ID string
	// Guardrail is the id of the named guardrail the rule belongs to, or "".
	Guardrail string
	Type      string
	Action    Action

	input, output bool
	full          bool // hold a whole stream before releasing any of it
	failOpen      bool // skip the rule when the content cannot be read
	limit         int  // max_tokens: estimated tokens
	whole         bool // judges a whole reply (json)
	find          []finder
}

// finder returns the byte spans of s that match.
type finder struct {
	spans func(s string) [][]int
	mask  string
}

// Error says which rule of a list is invalid. Reason never holds rule text.
type Error struct {
	Index  int // -1 for the list as a whole
	Reason string
}

// Error implements error.
func (e *Error) Error() string { return "guardrails: " + e.Reason }

type wireRule struct {
	Type     string   `json:"type"`
	Action   string   `json:"action"`
	On       string   `json:"on"`
	Buffer   string   `json:"buffer"`
	OnError  string   `json:"on_error"`
	Pattern  *string  `json:"pattern"`
	Words    []string `json:"words"`
	Entities []string `json:"entities"`
	Limit    *int     `json:"limit"`
	Domains  []string `json:"domains"`
}

// Parse compiles a policy's "guardrails" value. null gives no rules. Unknown
// types and fields are errors: a rule that cannot run must not be ignored.
func Parse(raw json.RawMessage) ([]Rule, error) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil, nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, &Error{Index: -1, Reason: "not a list of rules"}
	}
	if len(list) > MaxRules {
		return nil, &Error{Index: -1, Reason: "too many rules"}
	}
	rules := make([]Rule, 0, len(list))
	for i, item := range list {
		r, err := parseRule(item)
		if err != nil {
			return nil, &Error{Index: i, Reason: err.Error()}
		}
		r.ID = r.Type + "#" + strconv.Itoa(i)
		rules = append(rules, r)
	}
	return rules, nil
}

func parseRule(raw json.RawMessage) (Rule, error) {
	var w wireRule
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return Rule{}, errors.New("not a rule object with known fields")
	}
	r := Rule{Type: w.Type, Action: Action(w.Action)}
	switch r.Action {
	case Block, Redact, Audit:
	default:
		return r, errors.New("action must be block, redact or audit")
	}
	switch w.On {
	case "", "both":
		r.input, r.output = true, true
	case "input":
		r.input = true
	case "output":
		r.output = true
	default:
		return r, errors.New("on must be input, output or both")
	}
	switch w.Buffer {
	case "":
	case "full":
		r.full = true
	default:
		return r, errors.New("buffer must be full")
	}
	switch w.OnError {
	case "", "block":
	case "allow":
		r.failOpen = true
	default:
		return r, errors.New("on_error must be block or allow")
	}
	if (w.Pattern != nil && w.Type != typeRegex) || (w.Words != nil && w.Type != typeWords) ||
		(w.Entities != nil && w.Type != typePII) || (w.Limit != nil && w.Type != typeMaxTokens) ||
		(w.Domains != nil && w.Type != typeLinks) {
		return r, errors.New("a field does not belong to this rule type")
	}
	var err error
	switch w.Type {
	case typeRegex:
		r.find, err = regexFinder(w.Pattern)
	case typeWords:
		r.find, err = wordFinder(w.Words)
	case typePII:
		r.find, err = piiFinders(w.Entities)
	case typeMaxTokens:
		switch {
		case r.Action == Redact:
			err = errors.New("max_tokens cannot redact")
		case w.Limit == nil || *w.Limit < 1 || *w.Limit > maxTokensLimit:
			err = errors.New("limit is out of range")
		default:
			r.limit = *w.Limit
		}
	case typeSecrets:
		r.find = secretFinders(r.Action)
	case typeInjection:
		r.find = injectionFinders()
	case typeLinks:
		r.find, err = linkFinders(w.Domains, r.Action)
	case typeCode, typeJSON:
		if w.On != "" && w.On != "output" {
			return r, errors.New("this rule type checks replies only")
		}
		r.input, r.output = false, true
		if w.Type == typeCode {
			r.find = codeFinders(r.Action)
			break
		}
		if r.Action == Redact {
			err = errors.New("json cannot redact")
		}
		r.whole = true
	default:
		err = errors.New("unknown rule type")
	}
	return r, err
}

const mask = "[REDACTED]"

func regexFinder(p *string) ([]finder, error) {
	if p == nil || *p == "" || len(*p) > maxPattern {
		return nil, errors.New("pattern must be 1 to 512 bytes")
	}
	re, err := regexp.Compile(*p)
	if err != nil {
		return nil, errors.New("pattern is not a valid RE2 expression")
	}
	if re.MatchString("") {
		return nil, errors.New("pattern must not match empty text")
	}
	return []finder{{mask: mask, spans: func(s string) [][]int { return re.FindAllStringIndex(s, -1) }}}, nil
}

// wordFinder matches whole words, ignoring case. The boundaries are part of the
// expression so that a longer alternative can be retried at the same place.
func wordFinder(words []string) ([]finder, error) {
	if len(words) == 0 || len(words) > maxWords {
		return nil, errors.New("words must list 1 to 1000 entries")
	}
	quoted := make([]string, len(words))
	for i, w := range words {
		if strings.TrimSpace(w) == "" || len(w) > maxWordLen || !utf8.ValidString(w) {
			return nil, errors.New("a word is empty or too long")
		}
		quoted[i] = regexp.QuoteMeta(w)
	}
	slices.SortStableFunc(quoted, func(a, b string) int { return len(b) - len(a) })
	re, err := regexp.Compile(`(?i)(?:^|[^\p{L}\p{N}_])(` + strings.Join(quoted, "|") + `)(?:[^\p{L}\p{N}_]|$)`)
	if err != nil {
		return nil, errors.New("words are too large to compile")
	}
	return []finder{{mask: mask, spans: func(s string) [][]int {
		var out [][]int
		for off := 0; off < len(s); {
			m := re.FindStringSubmatchIndex(s[off:])
			if m == nil {
				break
			}
			out = append(out, []int{off + m[2], off + m[3]})
			off += m[3]
		}
		return out
	}}}, nil
}

var piiOrder = []string{"email", "credit_card", "ssn", "phone", "ip_address"}

var piiPatterns = map[string]*regexp.Regexp{
	"email":       regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`),
	"credit_card": regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`),
	"ssn":         regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`),
	"phone":       regexp.MustCompile(`\+\d[\d ().-]{7,18}\d\b|(?:\(\d{3}\) ?|\b\d{3}[-. ])\d{3}[-. ]\d{4}\b`),
	"ip_address":  regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1?\d?\d)\.){3}(?:25[0-5]|2[0-4]\d|1?\d?\d)\b`),
}

func piiFinders(entities []string) ([]finder, error) {
	if entities == nil {
		entities = piiOrder
	}
	if len(entities) == 0 {
		return nil, errors.New("entities must not be empty")
	}
	var out []finder
	for _, name := range entities {
		re, ok := piiPatterns[name]
		if !ok {
			return nil, errors.New("unknown PII entity")
		}
		spans := func(s string) [][]int { return re.FindAllStringIndex(s, -1) }
		if name == "credit_card" {
			spans = func(s string) [][]int {
				return slices.DeleteFunc(re.FindAllStringIndex(s, -1), func(m []int) bool { return !luhn(s[m[0]:m[1]]) })
			}
		}
		out = append(out, finder{spans: spans, mask: fmt.Sprintf("[REDACTED_%s]", strings.ToUpper(name))})
	}
	return out, nil
}

// luhn reports whether the digits of s pass the card number checksum.
func luhn(s string) bool {
	sum, n := 0, 0
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] < '0' || s[i] > '9' {
			continue
		}
		d := int(s[i] - '0')
		if n%2 == 1 {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		n++
	}
	return sum%10 == 0
}

// Set is the rules that apply to one key. A nil Set checks nothing.
type Set struct {
	in, out []Rule
	parts   *Set // without the whole-reply rules; nil when there are none
}

// NewSet returns nil when there are no rules.
func NewSet(rules []Rule) *Set {
	if len(rules) == 0 {
		return nil
	}
	s := &Set{}
	for _, r := range rules {
		if r.input {
			s.in = append(s.in, r)
		}
		if r.output {
			s.out = append(s.out, r)
		}
	}
	if whole := func(r Rule) bool { return r.whole }; slices.ContainsFunc(s.out, whole) {
		s.parts = &Set{in: s.in, out: slices.DeleteFunc(slices.Clone(s.out), whole)}
	}
	return s
}

// Fragments is the Set for text that is not a model's whole reply, such as a
// tool result or text to be spoken: the rules that judge a whole reply are left
// out.
func (s *Set) Fragments() *Set {
	if s == nil || s.parts == nil {
		return s
	}
	return s.parts
}

// HasInput reports whether requests are checked.
func (s *Set) HasInput() bool { return s != nil && len(s.in) > 0 }

// HasOutput reports whether replies are checked.
func (s *Set) HasOutput() bool { return s != nil && len(s.out) > 0 }

// failOpen reports whether every rule of a direction tolerates unreadable
// content.
func failOpen(rules []Rule) bool {
	return !slices.ContainsFunc(rules, func(r Rule) bool { return !r.failOpen })
}

// OpaqueInput is the verdict for a request whose content no rule can read,
// such as audio: ErrUnreadable unless every input rule allows that.
func (s *Set) OpaqueInput() (Report, error) {
	if !s.HasInput() {
		return Report{}, nil
	}
	if !failOpen(s.in) {
		return Report{}, ErrUnreadable
	}
	return Report{Skipped: true}, nil
}

// Hit is one rule's matches in one request or reply.
type Hit struct {
	Rule      string
	Guardrail string // Rule.Guardrail
	Action    Action
	Count     int
}

// Report is the verdict of one check. It never holds content.
type Report struct {
	Hits []Hit
	// Skipped says content could not be read and every rule allowed that.
	Skipped bool
	// Failed says a stream was ended because content could not be read.
	Failed bool
}

func (r *Report) add(rule *Rule, a Action, n int) {
	for i := range r.Hits {
		if r.Hits[i].Rule == rule.ID && r.Hits[i].Action == a {
			r.Hits[i].Count += n
			return
		}
	}
	r.Hits = append(r.Hits, Hit{Rule: rule.ID, Guardrail: rule.Guardrail, Action: a, Count: n})
}

// Has reports whether some rule acted with a.
func (r Report) Has(a Action) bool {
	return slices.ContainsFunc(r.Hits, func(h Hit) bool { return h.Action == a })
}

// span is a redaction: s[start:end] becomes mask.
type span struct {
	start, end int
	mask       string
}

// redactions returns the merged spans of every redact rule, in order.
func redactions(rules []Rule, s string, rep *Report) []span {
	var all []span
	for i := range rules {
		r := &rules[i]
		if r.Action != Redact {
			continue
		}
		for _, f := range r.find {
			for _, m := range f.spans(s) {
				all = append(all, span{m[0], m[1], f.mask})
				if rep != nil {
					rep.add(r, Redact, 1)
				}
			}
		}
	}
	slices.SortStableFunc(all, func(a, b span) int { return a.start - b.start })
	out := all[:0]
	for _, sp := range all {
		if n := len(out); n > 0 && sp.start < out[n-1].end {
			out[n-1].end = max(out[n-1].end, sp.end)
			continue
		}
		out = append(out, sp)
	}
	return out
}

// apply returns s[from:to] with the spans replaced. When masked is true, a
// span that began before from has had its mask written already.
func apply(s string, from, to int, spans []span, masked bool) string {
	var b strings.Builder
	at := from
	for _, sp := range spans {
		if sp.end <= from || sp.start >= to {
			continue
		}
		if sp.start > at {
			b.WriteString(s[at:sp.start])
		}
		if !masked || sp.start >= from {
			b.WriteString(sp.mask)
		}
		at = min(sp.end, to)
	}
	b.WriteString(s[at:to])
	return b.String()
}
