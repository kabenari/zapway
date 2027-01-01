package guardrails

// The hook of checks that run outside this package (WI-79). The stream filter
// hands them the text it releases and ends the reply when they say so. It does
// no I/O itself.

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/canonical"
)

// Watch is told the text of a streamed reply.
type Watch struct {
	// Hold keeps the whole reply back until the final check.
	Hold bool
	// AllowUnreadable lets content that cannot be read go out unchecked.
	AllowUnreadable bool
	// Check is called with final=false as the reply goes on: with the text so
	// far when a check is due, else with nil. It must not wait, and reports
	// whether an earlier check said to stop. With final=true it waits for the
	// verdict on the whole text.
	Check func(texts []string, final bool) (stop bool)
}

const (
	// firstCheck is how many characters go out before the first check of a
	// reply that is not held; the next is due each time the text has doubled.
	firstCheck = 1000
	// maxWatched is where collecting stops. It is the most a check accepts, so
	// a longer reply fails its check.
	maxWatched = 256 << 10
)

// watched is what a Stream keeps for its Watch.
type watched struct {
	watch       *Watch
	quiet       bool // a copy that only collects
	closed      bool // Close has run
	extra       []string
	bytes       int // collected
	chars, next int
	// finalAt is the length of text the last final check saw, 0 before it.
	finalAt int
}

// collect keeps released text for the checks.
func (s *Stream) collect(k channelKey, text string) {
	if s.watch == nil || text == "" {
		return
	}
	s.chars += utf8.RuneCountInString(text)
	if s.bytes <= maxWatched {
		s.channel(k).sent.WriteString(text)
		s.bytes += len(text)
	}
}

// noteExtra keeps a string that is not a delta of a channel, such as a tool's
// name or a refusal.
func (s *Stream) noteExtra(text string) {
	if text != "" && s.bytes <= maxWatched {
		s.extra = append(s.extra, text)
		s.bytes += len(text)
	}
}

// noter is noteExtra, or nil when nothing watches.
func (s *Stream) noter() func(string) {
	if s.watch == nil {
		return nil
	}
	return s.noteExtra
}

// texts is the reply so far, read as Texts reads a complete one.
func (s *Stream) texts() []string {
	var l textList
	w := &walker{sorted: true, note: l.add}
	for _, c := range s.channels {
		switch {
		case c.sent.Len() == 0:
		case held(c.key):
			w.value(c.sent.String(), "arguments", false)
		default:
			l.add(c.sent.String())
		}
	}
	// Events that end a part repeat its text.
	n := len(l.list)
	for _, e := range s.extra {
		if !slices.ContainsFunc(l.list[:n], func(t string) bool { return strings.Contains(t, e) }) {
			l.add(e)
		}
	}
	return l.list
}

// poll starts an interim check when one is due and ends the reply when an
// earlier one said so.
func (s *Stream) poll() {
	if s.watch == nil || s.full || s.terminated || s.passthrough {
		return
	}
	var texts []string
	if s.chars >= s.next {
		texts, s.next = s.texts(), s.chars*2
	}
	if s.watch.Check(texts, false) {
		s.terminate()
	}
}

// settle runs the final check before a reply is said to be complete. It runs
// again only if more text came after it, as with several choices.
func (s *Stream) settle() {
	if s.watch == nil || s.quiet || s.terminated || s.passthrough || s.finalAt == s.bytes+1 {
		return
	}
	s.finalAt = s.bytes + 1
	if s.watch.Check(s.texts(), true) {
		s.terminate()
	}
}

// mayPass reports whether content that cannot be read may go out unchecked.
func (s *Stream) mayPass() bool {
	return failOpen(s.rules) && (s.watch == nil || s.watch.AllowUnreadable)
}

// responseExtra reports whether the events of a Responses stream must lose the
// fields that repeat the text or hold noise.
func (s *Stream) responseExtra() bool { return s.watch != nil || rewrites(s.rules) }

// NewStream returns the filter of one reply, or nil when replies are neither
// checked by rules nor watched. id and model name the reply if it is stopped
// before the provider named it. watch may be nil.
func (s *Set) NewStream(surface canonical.Surface, id, model string, watch *Watch) *Stream {
	if !s.HasOutput() && watch == nil {
		return nil
	}
	var rules []Rule
	if s != nil {
		rules = s.out
	}
	st := &Stream{surface: surface, rules: rules, id: id, model: model,
		choices: map[int]bool{}, tools: map[int]bool{}, judged: map[int]bool{},
		full: slices.ContainsFunc(rules, func(r Rule) bool { return r.full })}
	if watch != nil {
		st.watch, st.next = watch, firstCheck
		st.full = st.full || watch.Hold
	}
	return st
}
