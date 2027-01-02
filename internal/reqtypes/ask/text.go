package ask

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/guardrails"
)

// MaxInput is the most text the decision model is sent, in characters.
const MaxInput = 4000

const (
	maxSystem  = 500
	maxEarlier = 3
)

// private holds the built-in personal-data and secrets finders, the same rules
// as the ready-made guardrails.
var private = func() *guardrails.Set {
	var rules []guardrails.Rule
	for _, t := range guardrails.Templates() {
		if t.ID != "pii" && t.ID != "secrets" {
			continue
		}
		r, err := guardrails.Parse(t.Rules)
		if err != nil {
			panic("ask: built-in rules: " + err.Error()) // fixed text, tested
		}
		rules = append(rules, r...)
	}
	return guardrails.NewSet(rules)
}()

// Text returns what to send for a request body, and false when the request
// must not leave: it cannot be read, or the local rules find personal data or a
// secret anywhere in it, not only in the part that would be sent. A request with
// no user text gives false too.
func Text(surface canonical.Surface, body []byte) (string, bool) {
	view, err := canonical.ViewFromBody(surface, body)
	if err != nil {
		return "", false
	}
	// Every string of the document, tool calls and results included.
	if _, rep, err := private.Input(surface, body); err != nil || len(rep.Hits) > 0 {
		return "", false
	}
	// And what the view read, should the two read the document differently.
	if found(view.Text()) {
		return "", false
	}
	text := compose(view)
	return text, text != "" && !found(text)
}

// found reports whether text holds personal data or a secret.
func found(text string) bool {
	body, err := json.Marshal(map[string]any{"messages": []map[string]string{{"role": "user", "content": text}}})
	if err != nil {
		return true
	}
	_, rep, err := private.Input(canonical.SurfaceChatCompletions, body)
	return err != nil || len(rep.Hits) > 0
}

// cut returns the first n characters of s.
func cut(s string, n int) string {
	if n <= 0 {
		return ""
	}
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// compose is the last user message, the start of the system prompt and up to
// three earlier user messages, 4,000 characters in all. Tool results, replies
// and files are never part of it. It is "" when there is no user text.
func compose(view canonical.ContentView) string {
	var system, users []string
	for _, m := range view.Messages {
		switch m.Role {
		case canonical.RoleSystem:
			system = append(system, m.Text())
		case canonical.RoleUser:
			users = append(users, m.Text())
		}
	}
	if len(users) == 0 {
		return ""
	}
	left := MaxInput
	// take writes a titled part within what is left.
	take := func(title, text string, limit int) string {
		head := title + ":\n"
		room := min(limit, left-utf8.RuneCountInString(head)-2)
		if room <= 0 || text == "" {
			return ""
		}
		part := head + cut(text, room) + "\n\n"
		left -= utf8.RuneCountInString(part)
		return part
	}
	last := take("Last user message", users[len(users)-1], MaxInput)
	sys := take("Start of the system prompt", cut(strings.Join(system, "\n"), maxSystem), maxSystem)
	var earlier []string
	for i := len(users) - 2; i >= 0 && i >= len(users)-1-maxEarlier; i-- {
		earlier = append(earlier, take("Earlier user message", users[i], MaxInput))
	}
	slices.Reverse(earlier)
	return strings.TrimRight(sys+strings.Join(earlier, "")+last, "\n")
}

// Typed is what is sent for a text an admin typed; false when it is private.
func Typed(text string) (string, bool) {
	if text == "" || found(text) {
		return "", false
	}
	out := compose(canonical.ContentView{Messages: []canonical.ViewMessage{{Role: canonical.RoleUser, Parts: []string{text}}}})
	return out, out != ""
}
