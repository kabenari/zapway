package router

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

type fxResult struct {
	Status     int  `json:"status"`
	RetryAfter int  `json:"retry_after_s"`
	Timeout    bool `json:"timeout"`
}

type fxExpect struct {
	Calls    []string `json:"calls"`
	Served   string   `json:"served"`
	ErrKind  string   `json:"error_kind"`
	NoTarget string   `json:"no_target"`
	SleepsMS []int64  `json:"sleeps_ms"`
	Timeout  bool     `json:"timeout_in_trail"`
}

type fixture struct {
	Config      json.RawMessage `json:"config"`
	AliasConfig json.RawMessage `json:"alias_config"` // a second config the alias points at
	Alias       bool            `json:"alias"`
	KeyConfig   bool            `json:"key_config"`
	Request     struct {
		Model    string            `json:"model"`
		Metadata map[string]string `json:"metadata"`
		Stream   bool              `json:"stream"`
	} `json:"request"`
	Deny      []string              `json:"deny"`
	Models    []string              `json:"models"`
	Unhealthy []string              `json:"unhealthy"`
	Rand      []float64             `json:"rand"`
	Upstreams map[string][]fxResult `json:"upstreams"`
	Expect    fxExpect              `json:"expect"`
}

type fakeHealth struct{ down map[string]bool }

func (h fakeHealth) Allow(l *Leaf) bool { return !h.down[l.Slug] }
func (h fakeHealth) Admit(l *Leaf) bool { return h.Allow(l) }
func (fakeHealth) Report(*Leaf, error)  {}

// modelsIn collects every "model" string in a config body.
func modelsIn(v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		if m, ok := x["model"].(string); ok && m != "" {
			*out = append(*out, m)
		}
		for k, c := range x {
			if k != "if" { // a condition's "model" is a glob, not a target
				modelsIn(c, out)
			}
		}
	case []any:
		for _, c := range x {
			modelsIn(c, out)
		}
	}
}

func TestConfigFixtures(t *testing.T) {
	files, err := filepath.Glob("testdata/configs/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f) //nolint:gosec // G304: f comes from Glob over testdata
		must(t, err)
		var group map[string]fixture
		must(t, json.Unmarshal(raw, &group))
		for name, fx := range group {
			t.Run(name, func(t *testing.T) { runFixture(t, fx) })
		}
	}
}

func runFixture(t *testing.T, fx fixture) {
	w := newWorld(t)
	models := fx.Models
	if models == nil && len(fx.Config) > 0 {
		var generic any
		must(t, json.Unmarshal(fx.Config, &generic))
		modelsIn(generic, &models)
	}
	for _, m := range models {
		w.model(w.orgA, m, true)
	}
	key := w.key(w.orgA, "")
	reqModel := fx.Request.Model
	if len(fx.Config) > 0 {
		id := w.config(w.orgA, "cfg", string(fx.Config))
		switch {
		case fx.Alias:
			w.alias(w.orgA, "team-default", id)
		case fx.KeyConfig:
			key.ConfigID = id
		}
	}
	if len(fx.AliasConfig) > 0 {
		w.alias(w.orgA, "team-default", w.config(w.orgA, "alias-cfg", string(fx.AliasConfig)))
	}
	snap := w.snap()

	rec := &sleepRecorder{}
	rnd := fx.Rand
	if len(rnd) == 0 {
		rnd = []float64{0.5}
	}
	down := map[string]bool{}
	for _, s := range fx.Unhealthy {
		down[s] = true
	}
	r := New(Options{Health: fakeHealth{down}, Sleep: rec.sleep, Rand: scriptRand(rnd...)})

	in := Input{Tags: fx.Request.Metadata, Stream: fx.Request.Stream}
	if len(fx.Deny) > 0 {
		in.Deny = denyList(fx.Deny)
	}
	var calls []string
	var runErr error
	plan, err := r.Resolve(snap, key, reqModel, in)
	var trail []Attempt
	served := ""
	if err == nil {
		next := map[string]int{}
		res, rerr := r.Run(t.Context(), plan, func(ctx context.Context, l *Leaf) error {
			calls = append(calls, l.Slug)
			seq := fx.Upstreams[l.Slug]
			i := next[l.Slug]
			next[l.Slug]++
			if i >= len(seq) {
				return nil
			}
			u := seq[i]
			switch {
			case u.Timeout:
				<-ctx.Done()
				return gwerr.Wrap(gwerr.KindRetryable, ctx.Err())
			case u.Status >= 200 && u.Status < 300:
				return nil
			}
			return httpErr(u.Status, time.Duration(u.RetryAfter)*time.Second)
		})
		trail, runErr = res.Trail, rerr
		if rerr == nil {
			served = res.Leaf.Slug
			res.Cancel()
		}
		err = rerr
	}

	e := fx.Expect
	if !slices.Equal(calls, e.Calls) {
		t.Errorf("calls = %v, want %v", calls, e.Calls)
	}
	if served != e.Served {
		t.Errorf("served = %q, want %q", served, e.Served)
	}
	var nt *NoTargetError
	switch {
	case e.NoTarget != "":
		if !errors.As(err, &nt) || string(nt.Primary) != e.NoTarget {
			t.Errorf("error = %v, want no-target %q", err, e.NoTarget)
		}
	case e.ErrKind != "":
		if err == nil || string(gwerr.KindOf(runErr)) != e.ErrKind {
			t.Errorf("error = %v, want kind %q", err, e.ErrKind)
		}
	case err != nil:
		t.Errorf("unexpected error: %v", err)
	}
	if e.SleepsMS != nil && !slices.Equal(rec.ms, e.SleepsMS) {
		t.Errorf("sleeps = %v, want %v", rec.ms, e.SleepsMS)
	}
	if e.Timeout && !slices.ContainsFunc(trail, func(a Attempt) bool { return a.Timeout }) {
		t.Errorf("no timed-out attempt in trail %+v", trail)
	}
}
