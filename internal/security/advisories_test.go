package security

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// web is an offline internet: it serves canned answers and records requests.
type web struct {
	bodies   map[string][]byte // by URL; a missing one answers 404
	down     bool
	requests []*http.Request
}

func (w *web) RoundTrip(r *http.Request) (*http.Response, error) {
	w.requests = append(w.requests, r)
	status, body := http.StatusOK, w.bodies[r.URL.String()]
	switch {
	case w.down:
		status, body = http.StatusBadGateway, nil
	case body == nil:
		status = http.StatusNotFound
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
}

func archive(t *testing.T, entries ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i, e := range entries {
		f, err := z.Create(string(rune('a'+i)) + ".json")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(f, e)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func entry(id, eco, pkg, introduced, fixed string, aliases ...string) string {
	b, _ := json.Marshal(map[string]any{"id": id, "aliases": aliases, "summary": "bad " + pkg,
		"database_specific": map[string]any{"severity": "HIGH"},
		"affected": []any{map[string]any{"package": map[string]any{"ecosystem": eco, "name": pkg},
			"ranges": []any{map[string]any{"type": "SEMVER", "events": []any{
				map[string]any{"introduced": introduced}, map[string]any{"fixed": fixed}}}}}}})
	return string(b)
}

var installed = []Component{
	{ecoGo, "example.com/planted", "1.2.0"},
	{ecoGo, "example.com/patched", "2.5.0"},
	{ecoGo, gatewayModule, "0.1.0"},
	{ecoNPM, "left-widget", "3.0.0"},
}

func fakeWeb(t *testing.T) *web {
	return &web{bodies: map[string][]byte{
		urlOSVGo: archive(t,
			entry("GO-2026-0001", "Go", "example.com/planted", "0", "1.3.0", "CVE-2026-1"),
			entry("GHSA-aaaa", "Go", "example.com/planted", "1.0.0", "1.3.0", "CVE-2026-1"),
			entry("GO-2026-0002", "Go", "example.com/patched", "0", "2.5.0"),
			entry("GO-2026-0003", "Go", "example.com/other", "0", "9.0.0")),
		urlOSVNPM: archive(t, entry("GHSA-bbbb", "npm", "left-widget", "0", "3.0.1")),
		urlGitHub: []byte(`[{"ghsa_id":"GHSA-ours","state":"published","severity":"low","summary":"ours",
			"vulnerabilities":[{"vulnerable_version_range":"< 0.2.0"}]}]`),
	}}
}

func (e *env) worker(w *web, at *time.Time) *Worker {
	return New(Options{Store: e.st, Transport: w, Components: installed, TempDir: e.t.TempDir(),
		Snapshots: snapshots(e), Now: func() time.Time { return *at }})
}

func (e *env) allow(value string) {
	e.t.Helper()
	if err := e.st.SetSetting(e.t.Context(), SettingAdvisoryDownloads, value); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) refreshAndScan(w *Worker) []store.SecurityFinding {
	e.t.Helper()
	if _, err := w.Refresh(e.t.Context()); err != nil {
		e.t.Log(err)
	}
	if err := w.Scan(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	got, err := e.st.ListSecurityFindings(e.t.Context(), e.org, store.FindingOpen, 100)
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

func TestNoOutsideCallWhileOff(t *testing.T) {
	e, net, at := newEnv(t), fakeWeb(t), now
	w := e.worker(net, &at)
	e.refreshAndScan(w)
	e.allow("off")
	e.refreshAndScan(w)
	if len(net.requests) != 0 {
		t.Fatalf("%d requests while off", len(net.requests))
	}
}

func TestAdvisories(t *testing.T) {
	e, net, at := newEnv(t), fakeWeb(t), now
	e.allow("on")
	w := e.worker(net, &at)
	got := e.refreshAndScan(w)

	// The planted version is reported once, with its fix; the fixed one is not.
	titles := []string{}
	for _, f := range got {
		titles = append(titles, f.Title)
	}
	slices.Sort(titles)
	want := []string{
		"example.com/planted 1.2.0 has a reported vulnerability (CVE-2026-1): fixed in 1.3.0",
		gatewayModule + " 0.1.0 has a reported vulnerability (GHSA-ours): fixed in 0.2.0",
		"left-widget 3.0.0 has a reported vulnerability (GHSA-bbbb): fixed in 3.0.1",
	}
	slices.Sort(want)
	if !slices.Equal(titles, want) {
		t.Fatalf("findings:\n%q\nwant:\n%q", titles, want)
	}

	// Nothing about what is installed left: three plain GETs of fixed URLs.
	if len(net.requests) != 3 {
		t.Fatalf("%d requests, want 3", len(net.requests))
	}
	for _, r := range net.requests {
		if r.Method != http.MethodGet || r.Body != nil || len(r.Header) != 0 ||
			!slices.Contains([]string{urlOSVGo, urlOSVNPM, urlGitHub}, r.URL.String()) {
			t.Errorf("request %s %s %v", r.Method, r.URL, r.Header)
		}
		for _, c := range installed[:2] {
			if s := r.URL.String(); strings.Contains(s, c.Name) || strings.Contains(s, c.Version) {
				t.Errorf("request names a component: %s", s)
			}
		}
	}

	// Not again until a day has passed.
	at = at.Add(23 * time.Hour)
	e.refreshAndScan(w)
	if len(net.requests) != 3 {
		t.Fatalf("downloaded again after 23h: %d requests", len(net.requests))
	}

	// A failed download keeps the copy, its findings and its age.
	net.down, at = true, at.Add(2*time.Hour)
	if got := e.refreshAndScan(w); len(got) != 3 {
		t.Fatalf("findings after a failed download = %d, want 3", len(got))
	}
	feeds, err := e.st.ListAdvisoryFeeds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range feeds {
		if !f.FetchedAt.Equal(now) || !f.AttemptedAt.Equal(at) || f.Error == "" || len(f.Advisories) < 3 {
			t.Errorf("feed %s: fetched %v, attempted %v, error %q", f.Source, f.FetchedAt, f.AttemptedAt, f.Error)
		}
	}
	// It retries after an hour, not every minute.
	n := len(net.requests)
	at = at.Add(30 * time.Minute)
	e.refreshAndScan(w)
	if len(net.requests) != n {
		t.Fatal("retried within the hour")
	}

	// Upgrading resolves the finding.
	net.down, at = false, at.Add(time.Hour)
	upgraded := New(Options{Store: e.st, Transport: net, TempDir: t.TempDir(), Snapshots: snapshots(e),
		Components: []Component{{ecoGo, "example.com/planted", "1.3.0"}}, Now: func() time.Time { return at }})
	if got := e.refreshAndScan(upgraded); len(got) != 0 {
		t.Fatalf("findings after upgrading: %v", kinds(got))
	}
}

func TestAffects(t *testing.T) {
	a := advisory{Ranges: [][]bounds{{{Introduced: "1.0.0"}, {Fixed: "1.2.0"}, {Introduced: "2.0.0"}, {LastAffected: "2.1.0"}}}}
	for v, want := range map[string]struct {
		hit   bool
		fixed string
	}{
		"0.9.0": {}, "1.0.0": {true, "1.2.0"}, "1.2.0-rc.1": {true, "1.2.0"}, "1.2.0": {}, "2.1.0": {true, ""}, "2.1.1": {},
	} {
		if hit, fixed := a.affects(v); hit != want.hit || fixed != want.fixed {
			t.Errorf("%s: %v %q, want %v %q", v, hit, fixed, want.hit, want.fixed)
		}
	}
	for expr, v := range map[string]string{">= 1.0, < 1.2.3": "1.2.2", "<= 1.4": "1.4.0", "= 2.0.0": "2.0.0", "nonsense": "7.0.0"} {
		ranges, exact := githubRange(expr)
		if hit, _ := (advisory{Ranges: ranges, Versions: exact}).affects(v); !hit {
			t.Errorf("%q does not cover %s", expr, v)
		}
	}
}

func TestComponents(t *testing.T) {
	npm, err := os.ReadFile("npm_components.json")
	if err != nil {
		t.Fatal(err)
	}
	info := &debug.BuildInfo{GoVersion: "go1.27rc1", Deps: []*debug.Module{{Path: "golang.org/x/net", Version: "v0.65.0"}}}
	got := components(info, "v1.0.0", npm)
	for _, c := range []Component{{ecoGo, "stdlib", "1.27.0-rc.1"}, {ecoGo, "golang.org/x/net", "0.65.0"}, {ecoGo, gatewayModule, "1.0.0"}} {
		if !slices.Contains(got, c) {
			t.Errorf("missing %v", c)
		}
	}
	if !slices.ContainsFunc(got, func(c Component) bool { return c.Ecosystem == ecoNPM && c.Name == "react" }) {
		t.Error("the npm list is missing react")
	}
	if slices.ContainsFunc(components(nil, "dev", npm), func(c Component) bool { return c.Name == gatewayModule }) {
		t.Error("a development build has no version of its own to match")
	}
}
