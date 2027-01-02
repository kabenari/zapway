package router

// Smart routing (WI-88): a config that names 2 to 4 targets, weakest first, and
// which one a type of request goes to. The router only checks the config and
// narrows a plan to the targets it is told: the data plane asks the decision
// model. Nothing here makes a network call.

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/reqtypes/ask"
	"github.com/zapway/zapway/internal/snapshot"
)

// Limits and defaults of a smart config.
const (
	minSmartTargets, maxSmartTargets = 2, 4
	minTimeLimitMS, maxTimeLimitMS   = 50, 2000
	defaultTimeLimitMS               = 300
	defaultMinConfidence             = 0.6
)

// targetName keeps a target name safe to state in a response header.
var targetName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,39}$`)

// Smart is the smart part of a config. It is immutable.
type Smart struct {
	// Model and Backup are the decision models, "provider/model"; Backup may be
	// empty.
	Model, Backup string
	TimeLimit     time.Duration
	MinConfidence float64
	Share         int // percent of conversations, 0 is off
	Default       int // index in Targets
	Answers       ask.Answers
	// Table maps a kind, then a difficulty, to an index in Targets. A missing
	// entry means the default.
	Table   map[string]map[string]int
	Targets []SmartTarget // weakest first
}

// SmartTarget is one target of a smart config. A nil field is not set, and the
// catalogue decides.
type SmartTarget struct {
	Name           string
	Tools, Images  *bool
	MaxInputTokens *int
}

// Index is the position of the target name, or -1.
func (s *Smart) Index(name string) int {
	return slices.IndexFunc(s.Targets, func(t SmartTarget) bool { return t.Name == name })
}

// SmartPick narrows a smart plan to these targets, tried in this order.
type SmartPick struct{ Targets []int }

// AllTargets is the pick that keeps every target of s, for pricing and for
// finding the usable ones.
func (s *Smart) AllTargets() *SmartPick {
	out := &SmartPick{Targets: make([]int, len(s.Targets))}
	for i := range out.Targets {
		out.Targets[i] = i
	}
	return out
}

// SmartRoute is the smart config a request would use.
type SmartRoute struct {
	*Smart
	ConfigID string
}

type wireSmart struct {
	Decision struct {
		Model         string   `json:"model"`
		Backup        string   `json:"backup"`
		Receivers     []string `json:"receivers"`
		TimeLimitMS   *int     `json:"time_limit_ms"`
		MinConfidence *float64 `json:"min_confidence"`
	} `json:"decision"`
	Share   *int                         `json:"share"`
	Default string                       `json:"default"`
	Answers ask.Answers                  `json:"answers"`
	Table   map[string]map[string]string `json:"table"`
}

// parseSmart checks a smart node. kids are its wire targets, already parsed as
// nodes. No error repeats text of the body.
func parseSmart(w *wireSmart, kids []wireNode, path string) (*Smart, error) {
	sp := join(path, "strategy.smart")
	if w == nil {
		return nil, bad(sp, "required with mode smart")
	}
	tp := join(path, "targets")
	if len(kids) < minSmartTargets || len(kids) > maxSmartTargets {
		return nil, bad(tp, "smart takes 2 to 4 targets")
	}
	s := &Smart{Model: w.Decision.Model, Backup: w.Decision.Backup, MinConfidence: defaultMinConfidence,
		TimeLimit: defaultTimeLimitMS * time.Millisecond, Answers: w.Answers, Table: map[string]map[string]int{}}
	for i, k := range kids {
		kp := fmt.Sprintf("%s[%d]", tp, i)
		if !targetName.MatchString(k.Name) || s.Index(k.Name) >= 0 {
			return nil, bad(kp+".name", "each target needs its own name: letters, digits, dot, dash or underscore, up to 40")
		}
		if k.MaxInputTokens != nil && *k.MaxInputTokens < 1 {
			return nil, bad(kp+".max_input_tokens", "must be at least 1")
		}
		s.Targets = append(s.Targets, SmartTarget{Name: k.Name, Tools: k.Tools, Images: k.Images, MaxInputTokens: k.MaxInputTokens})
	}

	slug, _, ok := snapshot.SplitSlug(s.Model)
	if !ok {
		return nil, bad(sp+".decision.model", "must be provider/model")
	}
	receivers := []string{slug}
	if s.Backup != "" {
		other, _, ok := snapshot.SplitSlug(s.Backup)
		if !ok || s.Backup == s.Model {
			return nil, bad(sp+".decision.backup", "must be another provider/model")
		}
		if other != slug {
			receivers = append(receivers, other)
		}
	}
	got := slices.Clone(w.Decision.Receivers)
	slices.Sort(got)
	slices.Sort(receivers)
	if !slices.Equal(got, receivers) {
		return nil, bad(sp+".decision.receivers", "must name exactly the providers of the decision model and backup")
	}
	if v := w.Decision.TimeLimitMS; v != nil {
		if *v < minTimeLimitMS || *v > maxTimeLimitMS {
			return nil, bad(sp+".decision.time_limit_ms", "must be 50 to 2000")
		}
		s.TimeLimit = time.Duration(*v) * time.Millisecond
	}
	if v := w.Decision.MinConfidence; v != nil {
		if math.IsNaN(*v) || *v < 0 || *v > 1 {
			return nil, bad(sp+".decision.min_confidence", "must be 0 to 1")
		}
		s.MinConfidence = *v
	}
	if w.Share == nil || *w.Share < 0 || *w.Share > 100 {
		return nil, bad(sp+".share", "required, 0 to 100")
	}
	s.Share = *w.Share
	if s.Default = s.Index(w.Default); s.Default < 0 {
		return nil, bad(sp+".default", "must name a target")
	}
	if ask.CheckAnswers(s.Answers) != "" {
		return nil, bad(sp+".answers", "each question needs 2 to 10 answers with a short name and a description")
	}
	has := func(list []ask.Answer, v string) bool {
		return slices.ContainsFunc(list, func(a ask.Answer) bool { return a.Value == v })
	}
	for kind, row := range w.Table {
		if !has(s.Answers.Kinds, kind) {
			return nil, bad(sp+".table", "its rows must be kinds of the answers")
		}
		s.Table[kind] = map[string]int{}
		for difficulty, name := range row {
			i := s.Index(name)
			if !has(s.Answers.Difficulty, difficulty) || i < 0 {
				return nil, bad(sp+".table", "each entry needs a difficulty of the answers and the name of a target")
			}
			s.Table[kind][difficulty] = i
		}
	}
	return s, nil
}

// Smart returns the smart part of the config a request for requested would use,
// or nil when it uses none. An unusable config gives nil: Resolve reports it.
// Only in.Tags and in.Stream are read.
func (r *Router) Smart(snap *snapshot.Snapshot, key *snapshot.Key, requested string, in Input) *SmartRoute {
	id := key.ConfigID
	if id == "" {
		a, ok := snap.Alias(key.OrgID, requested)
		if !ok {
			return nil
		}
		id = a.ConfigID
	}
	row, ok := snap.Config(id)
	if !ok || row.OrgID != key.OrgID {
		return nil
	}
	c, err := r.cacheFor(snap).get(r, snap, row)
	if err != nil {
		return nil
	}
	root, _ := c.match(reqView{tags: in.Tags, model: requested, stream: in.Stream})
	if root == nil || root.n.smart == nil {
		return nil
	}
	return &SmartRoute{Smart: root.n.smart, ConfigID: row.ID}
}

// SmartOf returns the smart part of a config body whose root, or else whose
// first condition, is smart. It is nil for a body without one.
func SmartOf(body []byte) (*Smart, [][]string, error) {
	c, err := Parse(body)
	if err != nil {
		return nil, nil, err
	}
	nodes := []*node{c.root}
	for i := range c.conds {
		nodes = append(nodes, c.conds[i].then)
	}
	for _, n := range nodes {
		if n == nil || n.smart == nil {
			continue
		}
		slugs := make([][]string, len(n.kids))
		var walk func(i int, n *node)
		walk = func(i int, n *node) {
			if n.slug != "" {
				slugs[i] = append(slugs[i], n.slug)
			}
			for _, k := range n.kids {
				walk(i, k)
			}
		}
		for i, k := range n.kids {
			walk(i, k)
		}
		return n.smart, slugs, nil
	}
	return nil, nil, nil
}

// smartNode builds the targets of a smart node that the request's pick names, in
// the pick's order; without a pick, the default alone.
func (b *planBuilder) smartNode(n *bnode) *rnode {
	order := []int{n.n.smart.Default}
	if b.in.Smart != nil {
		order = b.in.Smart.Targets
	}
	out := &rnode{n: n.n}
	was := b.strict
	b.strict = true
	defer func() { b.strict = was }()
	for _, i := range order {
		if i < 0 || i >= len(n.kids) {
			continue
		}
		if r := b.build(n.kids[i]); r != nil {
			r.target = i
			out.kids = append(out.kids, r)
		}
	}
	if len(out.kids) == 0 {
		return nil
	}
	return out
}

// denied reports whether policy rules a target out. Under a smart node the
// key's allow list applies to every target too, not only to the requested name.
func (b *planBuilder) denied(slug string) bool {
	if b.in.Deny == nil {
		return false
	}
	if b.in.Deny.TargetDenied(slug) {
		return true
	}
	a, ok := b.in.Deny.(interface{ CheckRequested(string) error })
	return b.strict && ok && a.CheckRequested(slug) != nil
}

// SmartTargets returns, by target index, the leaves a smart plan can send each
// of its targets to. It is nil for any other plan.
func (p *Plan) SmartTargets() map[int][]*Leaf {
	if p.root.n.smart == nil || p.root.leaf != nil {
		return nil
	}
	out := map[int][]*Leaf{}
	for _, k := range p.root.kids {
		sub := Plan{root: k, leaves: p.leaves}
		out[k.target] = sub.Servable()
	}
	return out
}

// smart tries the picked targets in order, falling back as fallback does, and
// notes which one served.
func (rn *run) smart(n *rnode) (bool, error) {
	var last error
	for _, k := range n.kids {
		if rn.ctx.Err() != nil {
			break
		}
		ok, err := rn.exec(k)
		if ok {
			rn.res.SmartTarget, rn.res.Smart = k.target, true
			return true, nil
		}
		if errors.Is(err, errSkipped) {
			continue
		}
		last = err
		if rn.client.Err() != nil || !fallbackEligible(err, nil) {
			return false, err
		}
	}
	if last == nil {
		return false, errSkipped
	}
	return false, last
}
