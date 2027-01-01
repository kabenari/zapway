package guardrails

// The text of a body as the rules read it, for checks that run elsewhere
// (WI-79). Both functions use the walker of the rules, in sorted key order.

import (
	"errors"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
)

// ErrFixed means a text that may not change, such as a key of a tool's own data
// or signed thinking, was to be changed.
var ErrFixed = errors.New("guardrails: a text that may not be changed was changed")

// textList collects strings, without blanks and repeats.
type textList struct {
	seen map[string]bool
	list []string
}

func (l *textList) add(s string) {
	if strings.TrimSpace(s) == "" || l.seen[s] {
		return
	}
	if l.seen == nil {
		l.seen = map[string]bool{}
	}
	l.seen[s] = true
	l.list = append(l.list, s)
}

// visit walks a request body, or with output a response body.
func (w *walker) visit(surface canonical.Surface, output bool, body []byte) (map[string]any, error) {
	v, err := decode(body)
	if err != nil {
		return nil, err
	}
	top, ok := v.(map[string]any)
	if !ok {
		return nil, ErrNotJSON
	}
	w.sorted = true
	switch {
	case output:
		if !w.reply(surface, top) {
			return nil, ErrUnreadable
		}
	case surface == canonical.SurfaceEmbeddings && hasNumber(top["input"]):
		return nil, ErrUnreadable
	default:
		w.request(top)
	}
	return top, nil
}

// Texts returns the strings the rules see in a request body, or with output in
// a response body, each once and without blanks.
func Texts(surface canonical.Surface, output bool, body []byte) ([]string, error) {
	var l textList
	w := &walker{note: l.add}
	if _, err := w.visit(surface, output, body); err != nil {
		return nil, err
	}
	return l.list, nil
}

// Replace returns body with each text of from changed to the one at the same
// place in to, re-encoded so that it is the document that was read (no
// duplicate keys). With no texts it only re-encodes.
func Replace(surface canonical.Surface, output bool, body []byte, from, to []string) ([]byte, error) {
	if len(from) != len(to) {
		return nil, ErrUnreadable
	}
	w := &walker{swap: make(map[string]string, len(from))}
	for i, s := range from {
		w.swap[s] = to[i]
	}
	top, err := w.visit(surface, output, body)
	if err != nil {
		return nil, err
	}
	if w.fixed {
		return nil, ErrFixed
	}
	return encode(top)
}
