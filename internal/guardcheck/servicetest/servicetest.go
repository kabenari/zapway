// Package servicetest is the suite every outside guardrail service passes
// (WI-80), and the fake it runs against. Fixtures are in the service's
// testdata: suite.json holds the settings and, for the allow, block and hide
// cases, the replies and verdicts; <case>.golden holds the requests expected.
package servicetest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/netguard"
)

var update = flag.Bool("update", false, "rewrite the golden requests")

// Request is one request a checker made.
type Request struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    any               `json:"body"`
}

// Handler answers one request; status 0 never answers.
type Handler func(Request) (status int, body string)

// Service fakes a service: every request goes to it, whatever host it names.
type Service struct {
	server *httptest.Server
	mu     sync.Mutex
	seen   []Request
}

// NewService serves handle until the test ends.
func NewService(t *testing.T, handle Handler) *Service {
	t.Helper()
	s := &Service{}
	done := make(chan struct{})
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req := Request{Method: r.Method, URL: r.Header.Get("X-Fake-URL"), Headers: map[string]string{}}
		for name := range r.Header {
			if name != "X-Fake-Url" && name != "User-Agent" && name != "Accept-Encoding" && name != "Content-Length" {
				req.Headers[name] = r.Header.Get(name)
			}
		}
		if json.Unmarshal(raw, &req.Body) != nil {
			req.Body = string(raw)
		}
		s.mu.Lock()
		s.seen = append(s.seen, req)
		s.mu.Unlock()
		status, body := handle(req)
		if status == 0 {
			select {
			case <-r.Context().Done():
			case <-done:
			}
			return
		}
		if status/100 == 3 {
			w.Header().Set("Location", "https://elsewhere.invalid/")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.server.Close)
	t.Cleanup(func() { close(done) })
	return s
}

// RoundTrip sends r to the fake, which records the address r named.
func (s *Service) RoundTrip(r *http.Request) (*http.Response, error) {
	to, err := url.Parse(s.server.URL)
	if err != nil {
		return nil, err
	}
	out := r.Clone(r.Context())
	out.Header.Set("X-Fake-URL", r.URL.String())
	out.URL.Scheme, out.URL.Host, out.Host = to.Scheme, to.Host, ""
	return http.DefaultTransport.RoundTrip(out)
}

// Requests lists what was asked, in a stable order.
func (s *Service) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.seen)
	slices.SortStableFunc(out, func(a, b Request) int {
		x, _ := json.Marshal(a.Body)
		y, _ := json.Marshal(b.Body)
		return cmp.Or(strings.Compare(a.URL, b.URL), strings.Compare(string(x), string(y)))
	})
	return out
}

// Env is what the gateway gives a checker, with s for the network.
func (s *Service) Env() guardcheck.Env {
	guard := &netguard.Guard{}
	return guardcheck.Env{CheckHost: guard.CheckHost, Listed: guard.Listed, HTTP: &http.Client{
		Transport:     s,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Checker makes the checker of kind id that talks to s.
func (s *Service) Checker(t *testing.T, id string, settings, secrets map[string]string) guardcheck.Checker {
	t.Helper()
	kind, ok := guardcheck.Lookup(id)
	if !ok {
		t.Fatalf("no kind %q", id)
	}
	c, err := kind.New(guardcheck.Config{Settings: settings, Secrets: secrets, Env: s.Env()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// Case is one recorded exchange.
type Case struct {
	Direction guardcheck.Direction `json:"direction"`
	Texts     []string             `json:"texts"`
	// Settings are laid over the suite's.
	Settings map[string]string `json:"settings"`
	// Replies are by the end of the request's path.
	Replies map[string]json.RawMessage `json:"replies"`
	Want    struct {
		Action guardcheck.Action `json:"action"`
		Texts  []string          `json:"texts"`
	} `json:"want"`
}

// Suite is a service's testdata/suite.json.
type Suite struct {
	Receiver string            `json:"receiver"`
	Settings map[string]string `json:"settings"`
	Secrets  map[string]string `json:"secrets"`
	// Setup replies, such as a token, are given in the failure cases too.
	Setup map[string]json.RawMessage `json:"setup"`
	Cases map[string]Case            `json:"cases"`
}

// Load reads testdata/suite.json.
func Load(t *testing.T) Suite {
	t.Helper()
	raw, err := os.ReadFile("testdata/suite.json")
	if err != nil {
		t.Fatal(err)
	}
	var s Suite
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("suite.json: %v", err)
	}
	return s
}

func route(replies map[string]json.RawMessage, r Request) (string, json.RawMessage, bool) {
	path, _, _ := strings.Cut(r.URL, "?")
	for end, body := range replies {
		if strings.HasSuffix(path, end) {
			return end, body, true
		}
	}
	return "", nil, false
}

// run asks one case, with fault answering in place of the replies it picks.
func (s Suite) run(t *testing.T, id string, c Case, timeout time.Duration, fault func(end string) (int, string, bool)) (*Service, guardcheck.Verdict, error) {
	t.Helper()
	svc := NewService(t, func(r Request) (int, string) {
		if _, body, ok := route(s.Setup, r); ok {
			return http.StatusOK, string(body)
		}
		end, body, ok := route(c.Replies, r)
		if !ok {
			return http.StatusNotFound, ""
		}
		if fault != nil {
			if status, body, ok := fault(end); ok {
				return status, body
			}
		}
		return http.StatusOK, string(body)
	})
	checker := svc.Checker(t, id, s.settings(c), s.Secrets)
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	v, err := checker.Check(ctx, guardcheck.Request{Guardrail: "suite", Direction: cmp.Or(c.Direction, guardcheck.DirRequest), Texts: c.Texts})
	return svc, v, err
}

func (s Suite) settings(c Case) map[string]string {
	out := maps.Clone(s.Settings)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, c.Settings)
	return out
}

// Run is the whole suite for the kind called id. secrets are laid over those of
// suite.json, for one that has to be generated.
func Run(t *testing.T, id string, secrets ...map[string]string) {
	t.Helper()
	kind, ok := guardcheck.Lookup(id)
	if !ok {
		t.Fatalf("no kind %q", id)
	}
	s := Load(t)
	for _, more := range secrets {
		maps.Copy(s.Secrets, more)
	}
	names := []string{"allow", "block"}
	if kind.CanHide {
		names = append(names, "hide")
	}
	for _, name := range names {
		if _, ok := s.Cases[name]; !ok {
			t.Fatalf("suite.json has no %q case", name)
		}
	}
	if len(s.Cases) != len(names) {
		t.Fatalf("suite.json has cases other than %v", names)
	}
	check := guardcheck.Check{Kind: id, On: "both", Mode: guardcheck.ModeAct, OnError: guardcheck.OnErrorBlock,
		TimeoutMS: 1000, Settings: s.Settings}
	if err := check.Validate(s.Secrets); err != nil {
		t.Fatalf("settings: %v", err)
	}
	if got := kind.Receiver(s.Settings); got != s.Receiver {
		t.Errorf("Receiver = %q, want %q", got, s.Receiver)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			c := s.Cases[name]
			svc, v, err := s.run(t, id, c, 5*time.Second, nil)
			if err != nil || v.Action != c.Want.Action || !slices.Equal(v.Texts, c.Want.Texts) {
				t.Errorf("Check = %q %q, %v; want %q %q", v.Action, v.Texts, err, c.Want.Action, c.Want.Texts)
			}
			golden(t, "testdata/"+name+".golden", svc.Requests())
		})
	}
	s.failures(t, id)
}

func (s Suite) failures(t *testing.T, id string) {
	t.Helper()
	allow := s.Cases["allow"]
	fails := func(name string, want guardcheck.Failure, timeout time.Duration, fault func(string) (int, string, bool)) {
		t.Run(name, func(t *testing.T) {
			_, v, err := s.run(t, id, allow, timeout, fault)
			var got guardcheck.Failure
			if !errors.As(err, &got) || got != want || v.Action != "" {
				t.Fatalf("Check = %q, %v; want %q", v.Action, err, want)
			}
			for _, hidden := range s.Secrets {
				if strings.Contains(err.Error(), hidden) {
					t.Errorf("the error holds a secret")
				}
			}
		})
	}
	every := func(status int, body string) func(string) (int, string, bool) {
		return func(string) (int, string, bool) { return status, body, true }
	}
	words := `{"error":{"message":"SERVICEWORDS"}}`
	fails("timeout", guardcheck.FailTimeout, 200*time.Millisecond, every(0, ""))
	fails("refused credentials 401", guardcheck.FailCredentials, 5*time.Second, every(401, words))
	fails("refused credentials 403", guardcheck.FailCredentials, 5*time.Second, every(403, words))
	fails("busy", guardcheck.FailBusy, 5*time.Second, every(429, words))
	fails("server error", guardcheck.StatusFailure(500), 5*time.Second, every(500, words))
	fails("redirect", guardcheck.StatusFailure(302), 5*time.Second, every(302, ""))
	// A 200 without the documented fields, from each call in turn.
	for end := range allow.Replies {
		for _, body := range []string{"", "SERVICEWORDS", "null", "{}", "[]", `"ok"`} {
			fails("malformed "+body+" from "+end, guardcheck.FailAnswer, 5*time.Second,
				func(got string) (int, string, bool) { return 200, body, got == end })
		}
	}
}

// varying is what differs from run to run in a signed request.
var varying = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`\d{8}T\d{6}Z`), "<time>"},
	{regexp.MustCompile(`/\d{8}/`), "/<date>/"},
	{regexp.MustCompile(`Signature=[0-9a-f]{64}`), "Signature=<signature>"},
	{regexp.MustCompile(`assertion=[^&"]+`), "assertion=<jwt>"},
}

func golden(t *testing.T, path string, requests []Request) {
	t.Helper()
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(requests); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, v := range varying {
		got = v.re.ReplaceAllString(got, v.with)
	}
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path) //nolint:gosec // G304: a fixture of the package under test
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("requests differ from %s:\n%s", path, got)
	}
}
