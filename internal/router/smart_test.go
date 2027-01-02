package router

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/pkg/gwerr"
)

const smartBody = `{"strategy":{"mode":"smart","smart":{
	"decision":{"model":"d/one","backup":"e/two","receivers":["e","d"]},
	"share":5,"default":"mid",
	"answers":{"difficulty":[{"value":"simple","description":"d"},{"value":"hard","description":"d"}],
		"kinds":[{"value":"chat","description":"d"},{"value":"code","description":"d"}]},
	"table":{"chat":{"simple":"small","hard":"mid"},"code":{"hard":"strong"}}}},
	"targets":[{"name":"small","model":"a/m","tools":true,"images":false,"max_input_tokens":100},
		{"name":"mid","strategy":{"mode":"fallback"},"targets":[{"model":"b/m"},{"model":"b/n"}]},
		{"name":"strong","model":"c/m"}]}`

func TestSmartConfigChecks(t *testing.T) {
	s, slugs, err := SmartOf([]byte(smartBody))
	must(t, err)
	if s.TimeLimit.Milliseconds() != 300 || s.MinConfidence != 0.6 || s.Share != 5 || s.Default != 1 ||
		s.Table["code"]["hard"] != 2 || len(s.Table["code"]) != 1 || *s.Targets[0].MaxInputTokens != 100 {
		t.Errorf("smart = %+v", s)
	}
	if !slices.Equal(slugs[1], []string{"b/m", "b/n"}) {
		t.Errorf("slugs = %v", slugs)
	}
	conditional := `{"model":"a/m","conditions":[{"if":{"metadata.x":"1"},"then":` + smartBody + `}]}`
	must(t, Validate([]byte(conditional)))
	if s, _, err := SmartOf([]byte(conditional)); err != nil || s == nil {
		t.Errorf("smart in a condition: %v %v", s, err)
	}
	for name, change := range map[string][2]string{
		"one target": {`{"name":"mid","strategy":{"mode":"fallback"},"targets":[{"model":"b/m"},{"model":"b/n"}]},
		{"name":"strong","model":"c/m"}`, ``},
		"same name":           {`"name":"strong"`, `"name":"mid"`},
		"no name":             {`"name":"strong",`, ``},
		"unsafe name":         {`"name":"strong"`, `"name":"a; b"`},
		"unknown default":     {`"default":"mid"`, `"default":"none"`},
		"unknown entry":       {`"hard":"strong"`, `"hard":"none"`},
		"unknown kind":        {`"code":{"hard"`, `"poem":{"hard"`},
		"unknown difficulty":  {`"code":{"hard"`, `"code":{"medium"`},
		"one answer":          {`,{"value":"code","description":"d"}`, ``},
		"no share":            {`"share":5,`, ``},
		"share over 100":      {`"share":5`, `"share":101`},
		"time limit low":      {`"receivers":["e","d"]`, `"receivers":["e","d"],"time_limit_ms":49`},
		"time limit high":     {`"receivers":["e","d"]`, `"receivers":["e","d"],"time_limit_ms":2001`},
		"confidence":          {`"receivers":["e","d"]`, `"receivers":["e","d"],"min_confidence":1.1`},
		"receiver missing":    {`"receivers":["e","d"]`, `"receivers":["d"]`},
		"receiver extra":      {`"receivers":["e","d"]`, `"receivers":["e","d","a"]`},
		"backup is the model": {`"backup":"e/two","receivers":["e","d"]`, `"backup":"d/one","receivers":["d"]`},
		"model is no slug":    {`"model":"d/one"`, `"model":"one"`},
		"nested smart":        {`"strategy":{"mode":"fallback"}`, `"strategy":{"mode":"smart"}`},
		"tools below":         {`{"model":"b/m"}`, `{"model":"b/m","tools":true}`},
		"saver in a target":   {`"strategy":{"mode":"fallback"}`, `"strategy":{"mode":"headroom","saver":{"at_percent":80,"model":"b/n"}}`},
		"saver deeper":        {`{"model":"b/m"}`, `{"strategy":{"mode":"headroom","saver":{"at_percent":80,"model":"b/n"}},"targets":[{"model":"b/m"}]}`},
		"zero input":          {`"max_input_tokens":100`, `"max_input_tokens":0`},
	} {
		body := strings.Replace(smartBody, change[0], change[1], 1)
		if body == smartBody {
			t.Fatalf("%s: nothing changed", name)
		}
		if name == "one target" {
			body = strings.Replace(body, `"max_input_tokens":100},`, `"max_input_tokens":100}`, 1)
		}
		err := Validate([]byte(body))
		var ce *ConfigError
		if !errors.As(err, &ce) || ce.Reason == "malformed JSON" {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, body := range []string{
		`{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m","images":true}]}`,
		`{"strategy":{"mode":"fallback","smart":{}},"targets":[{"model":"a/m"}]}`,
		`{"strategy":{"mode":"fallback"},"targets":[` + smartBody + `]}`,
		`{"strategy":{"mode":"smart"},"model":"a/m"}`,
	} {
		if Validate([]byte(body)) == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

// allowList is a policy with deny and allow lists.
type allowList struct {
	denyList
	allow denyList
}

func (a allowList) CheckRequested(name string) error {
	if a.allow != nil && !a.allow.TargetDenied(name) {
		return policy.ErrModelNotAllowed
	}
	return nil
}

func smartWorld(t *testing.T, body string) (*Router, func(in Input) (*Plan, error)) {
	t.Helper()
	w := newWorld(t)
	for _, s := range []string{"a/m", "b/m", "b/n", "c/m"} {
		w.model(w.orgA, s, true)
	}
	w.alias(w.orgA, "x", w.config(w.orgA, "x", body))
	r := New(Options{})
	snap := w.snap()
	return r, func(in Input) (*Plan, error) { return r.Resolve(snap, w.key(w.orgA, ""), "x", in) }
}

func slugsOf(p *Plan) []string {
	var out []string
	for _, l := range p.Servable() {
		out = append(out, l.Slug)
	}
	return out
}

func TestSmartPlanIsNarrowedToThePick(t *testing.T) {
	r, resolve := smartWorld(t, smartBody)
	for name, tc := range map[string]struct {
		pick *SmartPick
		want []string
	}{
		"no pick is the default":   {nil, []string{"b/m", "b/n"}},
		"the order of the pick":    {&SmartPick{Targets: []int{2, 1}}, []string{"c/m", "b/m", "b/n"}},
		"an unknown index ignored": {&SmartPick{Targets: []int{9, 0}}, []string{"a/m"}},
	} {
		p, err := resolve(Input{Smart: tc.pick})
		must(t, err)
		if got := slugsOf(p); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v", name, got)
		}
	}
	p, err := resolve(Input{Smart: &SmartPick{Targets: []int{2, 1}}})
	must(t, err)
	var tried []string
	res, err := r.Run(t.Context(), p, func(_ context.Context, l *Leaf) error {
		tried = append(tried, l.Slug)
		if l.Slug == "c/m" {
			return &gwerr.Error{Kind: gwerr.KindUpstream}
		}
		return nil
	})
	must(t, err)
	res.Cancel()
	if !res.Smart || res.SmartTarget != 1 || !slices.Equal(tried, []string{"c/m", "b/m"}) {
		t.Errorf("served %d (%v), tried %v", res.SmartTarget, res.Smart, tried)
	}
}

// Every target, the default too, must pass the key's allow and deny lists.
func TestSmartTargetsPassAllowAndDeny(t *testing.T) {
	_, resolve := smartWorld(t, smartBody)
	deny := allowList{denyList: denyList{"c/m"}, allow: denyList{"c/m", "a/m"}}
	p, err := resolve(Input{Deny: deny, Smart: &SmartPick{Targets: []int{0, 1, 2}}})
	must(t, err)
	got := p.SmartTargets()
	if len(got) != 1 || got[0][0].Slug != "a/m" {
		t.Errorf("usable = %v", got)
	}
	var nt *NoTargetError
	if _, err := resolve(Input{Deny: deny}); !errors.As(err, &nt) || nt.Primary != ReasonDenied {
		t.Errorf("default not allowed: %v", err)
	}
}

func TestSmartLookup(t *testing.T) {
	w := newWorld(t)
	id := w.config(w.orgA, "s", `{"model":"a/m","conditions":[{"if":{"stream":true},"then":`+smartBody+`}]}`)
	r := New(Options{})
	snap := w.snap()
	if got := r.Smart(snap, w.key(w.orgA, id), "x", Input{Stream: true}); got == nil || got.ConfigID != id || got.Share != 5 {
		t.Errorf("smart = %+v", got)
	}
	if got := r.Smart(snap, w.key(w.orgA, id), "x", Input{}); got != nil {
		t.Errorf("the condition did not match, got %+v", got)
	}
	if got := r.Smart(snap, w.key(w.orgA, ""), "a/m", Input{Stream: true}); got != nil {
		t.Errorf("a slug has no config, got %+v", got)
	}
}
