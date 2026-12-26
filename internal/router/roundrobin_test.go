package router

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

const rr3 = `{"strategy":{"mode":"roundrobin"},"targets":[{"model":"a/m","weight":2},{"model":"b/m"},{"model":"c/m"}]}`

// served runs p once, failing the slugs in errs, and returns the slugs tried.
func served(t *testing.T, r *Router, p *Plan, errs map[string]error) []string {
	t.Helper()
	var tried []string
	res, _ := r.Run(t.Context(), p, func(_ context.Context, l *Leaf) error {
		tried = append(tried, l.Slug)
		return errs[l.Slug]
	})
	res.Cancel()
	return tried
}

func TestRoundRobinWeighted(t *testing.T) {
	r := New(Options{})
	p := planFor(t, r, rr3, "a/m", "b/m", "c/m")
	hits := map[string]int{}
	for range 400 {
		hits[served(t, r, p, nil)[0]]++
	}
	if hits["a/m"] != 200 || hits["b/m"] != 100 || hits["c/m"] != 100 {
		t.Errorf("hits = %v, want 200/100/100", hits)
	}
}

func TestRoundRobinRest(t *testing.T) {
	now := time.Unix(1000, 0)
	r := New(Options{Now: func() time.Time { return now }})
	p := planFor(t, r, `{"strategy":{"mode":"roundrobin"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`, "a/m", "b/m")

	down := map[string]error{"a/m": httpErr(429, 45*time.Second)}
	if got := served(t, r, p, down); !slices.Equal(got, []string{"a/m", "b/m"}) {
		t.Fatalf("failover tried %v", got)
	}
	now = now.Add(44 * time.Second) // still resting: Retry-After, not the default
	for range 3 {
		if got := served(t, r, p, nil); !slices.Equal(got, []string{"b/m"}) {
			t.Fatalf("resting deployment was picked: %v", got)
		}
	}
	// Everything failing: the resting one is still tried, last.
	if got := served(t, r, p, map[string]error{"b/m": httpErr(503, 0)}); !slices.Equal(got, []string{"b/m", "a/m"}) {
		t.Fatalf("tried %v, want the resting one last", got)
	}
	// a/m succeeded just now, so it is awake and b/m rests.
	if got := served(t, r, p, nil); !slices.Equal(got, []string{"a/m"}) {
		t.Fatalf("tried %v", got)
	}
	now = now.Add(defaultRest)
	got := []string{served(t, r, p, nil)[0], served(t, r, p, nil)[0]}
	slices.Sort(got)
	if !slices.Equal(got, []string{"a/m", "b/m"}) {
		t.Errorf("after the rest both serve: %v", got)
	}
}

func TestRoundRobinBadRequestStops(t *testing.T) {
	r := New(Options{})
	p := planFor(t, r, `{"strategy":{"mode":"roundrobin"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`, "a/m", "b/m")
	bad := gwerr.New(gwerr.KindBadRequest, 400, "x", "x")
	if got := served(t, r, p, map[string]error{"a/m": bad}); !slices.Equal(got, []string{"a/m"}) {
		t.Errorf("tried %v", got)
	}
}

func TestDeploymentBody(t *testing.T) {
	want := []Deployment{{Model: "a/m", Weight: 2}, {Model: "b/m", Weight: 1}}
	body, err := DeploymentBody(json.RawMessage(`{"model":"x/y","total_timeout_ms":5000,"strategy":{"mode":"single"}}`), want)
	if err == nil {
		t.Fatalf("a leftover model key must not validate: %s", body)
	}
	body, err = DeploymentBody(json.RawMessage(`{"total_timeout_ms":5000}`), want)
	must(t, err)
	got, ok := Deployments(body)
	if !ok || !slices.Equal(got, want) {
		t.Errorf("Deployments(%s) = %v %v", body, got, ok)
	}
	for _, other := range []string{twoFallback, `{"model":"a/m"}`, `not json`} {
		if _, ok := Deployments(json.RawMessage(other)); ok {
			t.Errorf("%s is not a deployment group", other)
		}
	}
	for _, bad := range []string{
		`{"strategy":{"mode":"roundrobin"},"targets":[{"model":"a/m","weight":0}]}`,
		`{"strategy":{"mode":"roundrobin"},"targets":[{"targets":[{"model":"a/m"}]}]}`,
	} {
		if Validate(json.RawMessage(bad)) == nil {
			t.Errorf("%s should not validate", bad)
		}
	}
}
