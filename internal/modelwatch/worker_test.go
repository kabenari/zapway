package modelwatch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/pkg/provider"
)

type env struct {
	t     *testing.T
	st    *sqlite.Store
	org   string
	now   time.Time
	lists map[string][]provider.ModelInfo // by provider slug
	fail  map[string]error
	sent  []alerts.Alert
	down  bool
	feed  string
	gets  int
	w     *Worker
	hub   *alerts.Hub
}

func (e *env) Name() string { return "test" }

func (e *env) Send(_ context.Context, a alerts.Alert) error {
	if e.down {
		return errors.New("down")
	}
	e.sent = append(e.sent, a)
	return nil
}

func (e *env) RoundTrip(r *http.Request) (*http.Response, error) {
	e.gets++
	if r.URL.String() != FeedURL || e.feed == "" {
		return nil, errors.New("offline")
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(e.feed))}, nil
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	org, err := st.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, org: org.ID, now: time.Now().Add(time.Minute),
		lists: map[string][]provider.ModelInfo{}, fail: map[string]error{}}
	e.hub = alerts.NewHub(alerts.HubOptions{Store: st, Server: []alerts.Sender{e}, Now: func() time.Time { return e.now }})
	e.w = New(Options{
		Deps: Deps{Store: st, Now: func() time.Time { return e.now }},
		List: func(_ context.Context, p store.Provider) ([]provider.ModelInfo, error) {
			return e.lists[p.Slug], e.fail[p.Slug]
		},
		Alerts: e.hub, Transport: e,
	})
	return e
}

// provider adds a provider with one model per upstream id, named after it.
func (e *env) provider(slug, typ, settings string, upstream ...string) store.Provider {
	e.t.Helper()
	p, err := e.st.CreateProvider(e.t.Context(), store.Provider{OrgID: e.org, Slug: slug, Type: typ, Name: slug,
		Settings: json.RawMessage(settings), Enabled: true})
	if err != nil {
		e.t.Fatal(err)
	}
	for _, u := range upstream {
		e.model(p, u, u)
	}
	return p
}

func (e *env) model(p store.Provider, name, upstream string) {
	e.t.Helper()
	if _, err := e.st.CreateModel(e.t.Context(), store.Model{ProviderID: p.ID, Name: name, UpstreamID: upstream, Enabled: true}); err != nil {
		e.t.Fatal(err)
	}
}

func listed(ids ...string) []provider.ModelInfo {
	out := make([]provider.ModelInfo, len(ids))
	for i, id := range ids {
		out[i] = provider.ModelInfo{ID: id}
	}
	return out
}

func (e *env) scan() []string {
	e.t.Helper()
	if err := e.w.Scan(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	if err := e.hub.Dispatch(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	r, err := Build(e.t.Context(), e.w.o.Deps, e.org)
	if err != nil {
		e.t.Fatal(err)
	}
	out := []string{}
	for _, p := range r.Problems {
		out = append(out, p.Kind+" "+strings.Join(p.Models, ","))
	}
	return out
}

func (e *env) report() Report {
	e.t.Helper()
	r, err := Build(e.t.Context(), e.w.o.Deps, e.org)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func TestPlantedProblemsAreReportedOnce(t *testing.T) {
	e := newEnv(t)
	oa := e.provider("oa", "openai", `{}`, "gpt-gone", "gpt-old", "gpt-fine")
	e.model(oa, "copy", "gpt-fine")
	e.provider("br", "bedrock", `{"region":"eu-west-1"}`, "anthropic.claude-9-v1:0", "us.amazon.nova-v1:0")
	e.lists["oa"] = []provider.ModelInfo{{ID: "gpt-fine"}, {ID: "gpt-old", ShutdownAt: e.now.Add(20 * day)}}
	e.lists["br"] = listed("amazon.nova-v1:0")

	want := []string{"duplicate oa/copy,oa/gpt-fine", "missing_region br/anthropic.claude-9-v1:0",
		"removed oa/gpt-gone", "retiring oa/gpt-old"}
	for range 3 {
		if got := e.scan(); !slices.Equal(got, want) {
			t.Fatalf("problems = %q, want %q", got, want)
		}
		e.now = e.now.Add(2 * day)
	}
	if len(e.sent) != 4 {
		t.Fatalf("sent %d alerts, want 4: %v", len(e.sent), e.sent)
	}

	// The retiring model is sent again only at the next threshold.
	e.now = e.now.Add(9 * day) // 5 days left
	e.scan()
	e.scan()
	if len(e.sent) != 5 || !strings.Contains(e.sent[4].Text, "gpt-old") {
		t.Fatalf("sent %d alerts, want the 7-day one: %v", len(e.sent), e.sent)
	}
}

func TestSameModelInTwoRegionsIsNoDuplicate(t *testing.T) {
	e := newEnv(t)
	e.provider("a", "bedrock", `{"region":"eu-west-1"}`, "m-v1")
	e.provider("b", "bedrock", `{"region":"us-east-1"}`, "m-v1")
	e.lists["a"], e.lists["b"] = listed("m-v1"), listed("m-v1")
	if got := e.scan(); len(got) != 0 {
		t.Fatalf("problems = %q", got)
	}
	e.provider("c", "bedrock", `{"region":"us-east-1"}`, "m-v1")
	e.lists["c"] = listed("m-v1")
	if got := e.scan(); !slices.Equal(got, []string{"duplicate b/m-v1,c/m-v1"}) {
		t.Fatalf("problems = %q", got)
	}
}

func TestFailedLookupKeepsTheLastResult(t *testing.T) {
	e := newEnv(t)
	e.provider("oa", "openai", `{}`, "gpt-a", "gpt-b")
	// Never read: nothing is called removed.
	e.fail["oa"] = errors.New("The provider did not answer in time.")
	if got := e.scan(); len(got) != 0 {
		t.Fatalf("problems before any list = %q", got)
	}
	read := e.now.Add(2 * time.Hour)
	e.now, e.fail["oa"], e.lists["oa"] = read, nil, listed("gpt-a")
	want := []string{"removed oa/gpt-b"}
	if got := e.scan(); !slices.Equal(got, want) {
		t.Fatalf("problems = %q", got)
	}
	for _, broken := range []struct {
		list []provider.ModelInfo
		err  error
	}{{nil, errors.New("HTTP 500")}, {nil, nil}} {
		e.now = e.now.Add(25 * time.Hour)
		e.lists["oa"], e.fail["oa"] = broken.list, broken.err
		if got := e.scan(); !slices.Equal(got, want) {
			t.Fatalf("problems after a failure = %q, want %q", got, want)
		}
		p := e.report().Providers[0]
		if p.Error == "" || !p.FetchedAt.Equal(read.UTC().Truncate(time.Millisecond)) {
			t.Fatalf("status = %+v, want the error and the age of the good list", p)
		}
	}
	// A model set up after the list was read is not judged by it.
	ps, _ := e.st.ListProviders(t.Context(), e.org)
	e.now = time.Now().Add(-time.Hour)
	l, _ := e.st.ListModelListings(t.Context())
	l[0].FetchedAt = e.now
	if err := e.st.SaveModelListing(t.Context(), l[0]); err != nil {
		t.Fatal(err)
	}
	e.model(ps[0], "new", "gpt-new")
	for _, p := range e.report().Problems {
		if p.UpstreamID == "gpt-new" {
			t.Fatalf("a new model is reported: %+v", p)
		}
	}
}

func TestPublicFeedNeedsAnAdmin(t *testing.T) {
	e := newEnv(t)
	e.provider("oa", "openai", `{}`, "gpt-4o")
	e.lists["oa"] = listed("gpt-4o", "gpt-4o-2")
	e.feed = `{"items":[{"_deprecation":{"provider":"OpenAI","model_id":"gpt-4o","shutdown_date":"` +
		e.now.Add(10*day).Format(time.DateOnly) + `","replacement_models":["gpt-4o-2"]}}]}`
	if got := e.scan(); len(got) != 0 || e.gets != 0 {
		t.Fatalf("feed used without consent: %q, %d downloads", got, e.gets)
	}
	if err := e.st.SetSetting(t.Context(), SettingPublicFeed, "on"); err != nil {
		t.Fatal(err)
	}
	if got := e.scan(); !slices.Equal(got, []string{"retiring oa/gpt-4o"}) {
		t.Fatalf("problems = %q", got)
	}
	p := e.report().Problems[0]
	if p.DateSource != FromFeed || p.Replacement == nil || p.Replacement.UpstreamID != "gpt-4o-2" ||
		p.Replacement.InputNano != nil {
		t.Fatalf("problem = %+v %+v", p, p.Replacement)
	}
	// A broken download keeps the copy.
	e.feed, e.now = `{"items":[]}`, e.now.Add(25*time.Hour)
	if got := e.scan(); len(got) != 1 {
		t.Fatalf("problems after a broken feed = %q", got)
	}
}

func TestAlertsAreRetriedWhenNotDelivered(t *testing.T) {
	e := newEnv(t)
	e.provider("oa", "openai", `{}`, "gone")
	e.lists["oa"] = listed("other")
	e.down = true
	e.scan()
	e.down = false
	e.now = e.now.Add(10 * time.Second) // the first retry
	e.scan()
	e.scan()
	if len(e.sent) != 1 {
		t.Fatalf("sent = %d", len(e.sent))
	}
}

func TestListedNames(t *testing.T) {
	list := []entry{{ID: "llama3:latest"}, {ID: "claude-x-20250101"}, {ID: "a.model-v1:0"}}
	for _, c := range []struct {
		typ, id       string
		found, judged bool
	}{
		{"openaicompat", "llama3", true, true},
		{"anthropic", "claude-x", true, true},
		{"anthropic", "claude-x-latest", false, false},
		{"anthropic", "claude", false, true},
		{"bedrock", "eu.a.model-v1:0", true, true},
		{"bedrock", "arn:aws:bedrock:x", false, false},
	} {
		if _, found, judged := find(c.typ, c.id, list); found != c.found || judged != c.judged {
			t.Errorf("find(%s, %s) = %v, %v", c.typ, c.id, found, judged)
		}
	}
}

func TestSwitchedOffListsNothing(t *testing.T) {
	e := newEnv(t)
	e.provider("oa", "openai", `{}`, "gpt")
	var on atomic.Bool
	asked, listedModels := make(chan struct{}), make(chan struct{}, 1)
	o := e.w.o
	o.Interval = time.Millisecond
	o.Enabled = func(context.Context) bool {
		select {
		case asked <- struct{}{}:
		default:
		}
		return on.Load()
	}
	o.List = func(context.Context, store.Provider) ([]provider.ModelInfo, error) {
		select {
		case listedModels <- struct{}{}:
		default:
		}
		return listed("gpt"), nil
	}
	w := New(o)
	w.Start(t.Context())
	defer w.Stop()
	<-asked
	<-asked
	select {
	case <-listedModels:
		t.Fatal("the provider was asked while the watch is off")
	default:
	}
	on.Store(true)
	select {
	case <-listedModels:
	case <-time.After(10 * time.Second):
		t.Fatal("turning the watch on did nothing")
	}
}
