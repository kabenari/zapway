package dataplane

import (
	"context"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

type sampler struct{ ch chan LabelSample }

func newSampler() *sampler { return &sampler{ch: make(chan LabelSample, 2048)} }

func (s *sampler) Offer(v LabelSample) bool { s.ch <- v; return true }

// labelOn switches labelling on for the test key.
func (e *env) labelOn(mutate func(*store.RequestTypeSettings)) {
	e.t.Helper()
	v := store.RequestTypeSettings{OrgID: e.orgID, Enabled: true, Model: "mock/gpt-test", Backup: "local/llama",
		PayKeyID: e.keyID, Share: 100, KeyIDs: []string{e.keyID}, DailyCapNanoUSD: 1}
	if mutate != nil {
		mutate(&v)
	}
	_, err := e.st.PutRequestTypeSettings(e.t.Context(), v)
	must(e.t, err)
	e.rebuild()
}

func (e *env) labelling(s *sampler, rnd func(int) int) *httptest.Server {
	e.handler = NewHandler(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Admitter: e.adm, Labeller: s, Rand: rnd})
	return e.server()
}

// send posts one request and waits for it to end, so its offer has been made.
func (e *env) send(srv *httptest.Server, path, body string) {
	e.t.Helper()
	resp := e.doPath(srv, http.MethodPost, path, body)
	readAll(e.t, resp.Body)
	e.events.next(e.t.(*testing.T))
	// The offer follows the event in the same goroutine; closing the server
	// waits for it.
}

func offered(srv *httptest.Server, s *sampler) int {
	srv.Close() // waits for the handlers
	return len(s.ch)
}

func TestLabelPicksOnlyWhatItMay(t *testing.T) {
	messages := `{"model":"mock/gpt-test","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
	cases := []struct {
		name       string
		set        func(*store.RequestTypeSettings)
		policy     string
		path, body string
		want       int
	}{
		{name: "chat", path: "/v1/chat/completions", body: chatBody("mock/gpt-test", ""), want: 1},
		{name: "messages", path: "/v1/messages", body: messages, want: 1},
		{name: "responses", path: "/v1/responses", body: `{"model":"mock/gpt-test","input":"hi"}`, want: 1},
		{name: "a token count", path: "/v1/messages/count_tokens", body: messages},
		{name: "a key not switched on", set: func(v *store.RequestTypeSettings) { v.KeyIDs = []string{"key_other"} },
			path: "/v1/chat/completions", body: chatBody("mock/gpt-test", "")},
		{name: "switched off", set: func(v *store.RequestTypeSettings) { v.Enabled = false },
			path: "/v1/chat/completions", body: chatBody("mock/gpt-test", "")},
		{name: "zero retention", policy: `{"zero_retention":true}`, path: "/v1/chat/completions", body: chatBody("mock/gpt-test", "")},
		{name: "the model is denied", policy: `{"deny":["mock/*"]}`, path: "/v1/chat/completions", body: chatBody("local/llama", "")},
		{name: "the backup is denied", policy: `{"deny":["local/*"]}`, path: "/v1/chat/completions", body: chatBody("mock/gpt-test", "")},
		{name: "a refused request", path: "/v1/chat/completions", body: chatBody("mock/none", "")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := newChatEnv(t, okChat, envOpts{})
			if tc.policy != "" {
				e.keyPolicy(tc.policy)
			}
			e.labelOn(tc.set)
			s := newSampler()
			srv := e.labelling(s, nil)
			e.send(srv, tc.path, tc.body)
			if got := offered(srv, s); got != tc.want {
				t.Fatalf("offered %d, want %d", got, tc.want)
			}
		})
	}
}

func TestLabelSampleHoldsTheBodyAfterGuardrails(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.keyPolicy(`{"guardrails":[{"type":"blocked_words","action":"redact","words":["tundra"]}]}`)
	e.labelOn(nil)
	s := newSampler()
	srv := e.labelling(s, nil)
	e.send(srv, "/v1/chat/completions", strings.Replace(chatBody("mock/gpt-test", ""), sentinelPrompt, "the tundra", 1))
	if offered(srv, s) != 1 {
		t.Fatal("not offered")
	}
	got := <-s.ch
	if strings.Contains(string(got.Body), "tundra") || !strings.Contains(string(got.Body), "REDACTED") {
		t.Errorf("body = %s", got.Body)
	}
	if got.KeyID != e.keyID || got.TeamID != e.teamID || got.Provider != "mock" || got.Model != "gpt-test" ||
		got.InputTokens != 11 || got.OutputTokens != 7 {
		t.Errorf("sample = %+v", got)
	}
}

// The playground, jobs and the other in-process callers are never labelled.
func TestLabelNeverPicksInProcessRequests(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.labelOn(nil)
	s := newSampler()
	g := New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Admitter: e.adm, Labeller: s})
	for _, source := range []string{"", SourceSkill, SourceBenchmark} {
		w := httptest.NewRecorder()
		ev, err := g.RunAsKey(t.Context(), w, JobRequest{Endpoint: "/v1/chat/completions", KeyID: e.keyID,
			Header: http.Header{}, Body: []byte(chatBody("mock/gpt-test", "")), Source: source})
		must(t, err)
		if w.Code != 200 || ev.Tags[TagSource] == "" {
			t.Fatalf("%q: %d %+v", source, w.Code, ev)
		}
	}
	if len(s.ch) != 0 {
		t.Errorf("offered %d", len(s.ch))
	}
	if JobEndpoint("/v1/decisions") {
		t.Error("async jobs can reach decisions")
	}
}

// A seeded source gives the share within tolerance; 100 takes everything.
func TestLabelShare(t *testing.T) {
	for _, tc := range []struct{ share, low, high int }{{25, 70, 130}, {100, 400, 400}} {
		e, _ := newChatEnv(t, okChat, envOpts{})
		e.labelOn(func(v *store.RequestTypeSettings) { v.Share = tc.share })
		s := newSampler()
		srv := e.labelling(s, rand.New(rand.NewPCG(1, 2)).IntN) //nolint:gosec // a seeded source, for the test
		for range 400 {
			e.send(srv, "/v1/chat/completions", chatBody("mock/gpt-test", ""))
		}
		if got := offered(srv, s); got < tc.low || got > tc.high {
			t.Errorf("share %d: %d of 400, want %d to %d", tc.share, got, tc.low, tc.high)
		}
	}
}

// A candidate request, like any other, reads only the snapshot.
func TestLabelCandidateNoStoreAccess(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.labelOn(nil)
	mgr := snapshot.NewManager(e.st, e.dec, snapshot.Options{})
	must(t, mgr.Start(t.Context()))
	t.Cleanup(mgr.Stop)
	s := newSampler()
	e.handler = NewHandler(Deps{Snapshots: mgr.Holder(), Providers: e.reg, Usage: e.events, Labeller: s})
	srv := e.server()
	must(t, e.st.Close())
	e.send(srv, "/v1/chat/completions", chatBody("mock/gpt-test", ""))
	if offered(srv, s) != 1 {
		t.Fatal("not offered")
	}
}

type discardLabels struct{}

func (discardLabels) Offer(LabelSample) bool { return true }

// BenchmarkLabelPick compares a request with labelling off and on.
func BenchmarkLabelPick(b *testing.B) {
	for _, on := range []bool{false, true} {
		b.Run(map[bool]string{false: "off", true: "on"}[on], func(b *testing.B) {
			e := newEnv(b, http.HandlerFunc(okChat), envOpts{})
			_, err := e.st.PutRequestTypeSettings(b.Context(), store.RequestTypeSettings{OrgID: e.orgID, Enabled: on,
				Model: "mock/gpt-test", PayKeyID: e.keyID, Share: 100, KeyIDs: []string{e.keyID}, DailyCapNanoUSD: 1})
			must(b, err)
			snap, err := snapshot.Build(b.Context(), e.st, e.dec, 2, time.Now())
			must(b, err)
			e.hold.p.Store(snap)
			h := NewHandler(Deps{Snapshots: e.hold, Providers: e.reg, Admitter: e.adm, Labeller: discardLabels{}})
			body := chatBody("mock/gpt-test", "")
			b.ReportAllocs()
			for b.Loop() {
				req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+e.token)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatal(rec.Code, rec.Body)
				}
			}
		})
	}
}
