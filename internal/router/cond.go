package router

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/policy"
)

type matchKind uint8

const (
	matchMeta matchKind = iota
	matchModel
	matchStream
)

// matcher is one compiled entry of a condition's "if" object.
type matcher struct {
	kind matchKind
	key  string   // metadata tag name
	vals []string // any-of
	b    bool
}

// reqView is the request data conditions may read. It never includes the key's
// static metadata.
type reqView struct {
	tags   map[string]string
	model  string
	stream bool
}

func compileIf(m map[string]json.RawMessage, path string) ([]matcher, error) {
	if len(m) == 0 {
		return nil, bad(path, "empty")
	}
	out := make([]matcher, 0, len(m))
	for k, raw := range m {
		switch {
		case k == "stream":
			var b bool
			if err := json.Unmarshal(raw, &b); err != nil {
				return nil, bad(path+".stream", "must be a bool")
			}
			out = append(out, matcher{kind: matchStream, b: b})
		case k == "model" || strings.HasPrefix(k, "metadata."):
			vals, err := stringOrList(raw)
			if err != nil {
				return nil, bad(pathFor(k, path), "must be a string or a non-empty list of strings")
			}
			mt := matcher{kind: matchModel, vals: vals}
			if k != "model" {
				mt = matcher{kind: matchMeta, key: strings.TrimPrefix(k, "metadata."), vals: vals}
				if mt.key == "" {
					return nil, bad(path, "empty metadata key")
				}
			}
			out = append(out, mt)
		default:
			return nil, bad(path, "unknown condition key")
		}
	}
	// Map order is random; sort so matching cost and behaviour are stable.
	slices.SortFunc(out, func(a, b matcher) int {
		if a.kind != b.kind {
			return int(a.kind) - int(b.kind)
		}
		return strings.Compare(a.key, b.key)
	})
	return out, nil
}

// pathFor names a condition key without echoing arbitrary key text: only the
// two known shapes reach it.
func pathFor(k, path string) string {
	if k == "model" {
		return path + ".model"
	}
	return path + ".metadata"
}

func stringOrList(raw json.RawMessage) ([]string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return []string{s}, nil
	}
	var l []string
	if err := json.Unmarshal(raw, &l); err != nil || len(l) == 0 {
		return nil, errors.New("not a string or list of strings")
	}
	return l, nil
}

// match reports whether every matcher holds.
func (c *cond) match(v reqView) bool {
	for i := range c.ms {
		m := &c.ms[i]
		switch m.kind {
		case matchMeta:
			val, ok := v.tags[m.key]
			if !ok || !slices.Contains(m.vals, val) {
				return false
			}
		case matchModel:
			if !slices.ContainsFunc(m.vals, func(p string) bool { return policy.MatchName(p, v.model) }) {
				return false
			}
		case matchStream:
			if v.stream != m.b {
				return false
			}
		}
	}
	return true
}
