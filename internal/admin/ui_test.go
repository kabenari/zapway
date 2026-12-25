package admin_test

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/health"
)

const indexHTML = `<!doctype html><html><body><div id="root"></div><script type="module" src="/assets/app-abc.js"></script></body></html>`

func uiFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":         {Data: []byte(indexHTML)},
		"assets/app-abc.js":  {Data: []byte("console.log(1)")},
		"assets/app-abc.css": {Data: []byte("body{}")},
		"assets/font.woff2":  {Data: []byte("w")},
		"favicon.svg":        {Data: []byte("<svg/>")},
		"favicon.ico":        {Data: []byte("i")},
		"logo.png":           {Data: []byte("p")},
		"data.json":          {Data: []byte("{}")},
		"robots.txt":         {Data: []byte("x")},
		".gitkeep":           {Data: nil},
	}
}

func isHTML(r resp) bool { return strings.Contains(r.Header.Get("Content-Type"), "text/html") }

func TestUIServesIndexAtRoot(t *testing.T) {
	f := newFx(t, withUI(uiFS()))
	r := f.send(req{method: "GET", path: "/"})
	if r.Code != 200 || string(r.Body) != indexHTML {
		t.Fatalf("got %d %q", r.Code, r.Body)
	}
	if ct := r.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("content-type = %q", ct)
	}
	if cc := r.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("cache-control = %q", cc)
	}
	if r.Header.Get("ETag") == "" {
		t.Error("no ETag")
	}
}

func TestUISPAFallback(t *testing.T) {
	tests := []struct {
		name, path string
		want       int
		html       bool
	}{
		{"login deep link", "/login", 200, true},
		{"providers deep link", "/providers", 200, true},
		{"provider detail deep link", "/providers/prov_123", 200, true},
		{"keys deep link", "/keys", 200, true},
		{"missing script is not html", "/assets/missing.js", 404, false},
		{"missing image is not html", "/nope.png", 404, false},
		{"unknown api path", "/api/anything", 404, false},
	}
	f := newFx(t, withUI(uiFS()))
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := f.send(req{method: "GET", path: tc.path})
			if r.Code != tc.want {
				t.Fatalf("status = %d, want %d", r.Code, tc.want)
			}
			if isHTML(r) != tc.html {
				t.Errorf("html = %v, want %v (content-type %q)", isHTML(r), tc.html, r.Header.Get("Content-Type"))
			}
			if tc.want == 200 && string(r.Body) != indexHTML {
				t.Errorf("body is not the index: %q", r.Body)
			}
		})
	}
	t.Run("path traversal exposes nothing outside the table", func(t *testing.T) {
		for _, p := range []string{"/assets/../index.html", "//", "/%2e%2e/etc/passwd", "/assets/%2e%2e/%2e%2e/go.mod"} {
			r := f.send(req{method: "GET", path: p})
			if r.Code == 200 && string(r.Body) != indexHTML {
				t.Errorf("%s leaked %q", p, r.Body)
			}
		}
	})
}

func TestUIAssetHeaders(t *testing.T) {
	tests := []struct {
		path, ct  string
		immutable bool
	}{
		{"/assets/app-abc.js", "text/javascript; charset=utf-8", true},
		{"/assets/app-abc.css", "text/css; charset=utf-8", true},
		{"/favicon.svg", "image/svg+xml", false},
		{"/favicon.ico", "image/x-icon", false},
		{"/logo.png", "image/png", false},
		{"/data.json", "application/json", false},
		{"/robots.txt", "text/plain; charset=utf-8", false},
		{"/assets/font.woff2", "application/octet-stream", true},
	}
	f := newFx(t, withUI(uiFS()))
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			r := f.send(req{method: "GET", path: tc.path})
			if r.Code != 200 {
				t.Fatalf("status = %d", r.Code)
			}
			if got := r.Header.Get("Content-Type"); got != tc.ct {
				t.Errorf("content-type = %q, want %q", got, tc.ct)
			}
			if r.Header.Get("X-Content-Type-Options") != "nosniff" {
				t.Error("missing nosniff")
			}
			imm := strings.Contains(r.Header.Get("Cache-Control"), "immutable")
			if imm != tc.immutable {
				t.Errorf("immutable = %v, want %v (%q)", imm, tc.immutable, r.Header.Get("Cache-Control"))
			}
		})
	}
}

func TestUISecurityHeaders(t *testing.T) {
	f := newFx(t, withUI(uiFS()))
	for _, tc := range []struct{ name, method, path string }{
		{"index", "GET", "/"},
		{"asset", "GET", "/assets/app-abc.js"},
		{"404", "GET", "/assets/missing.js"},
		{"405", "POST", "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := f.send(req{method: tc.method, path: tc.path})
			csp := r.Header.Get("Content-Security-Policy")
			for _, want := range []string{"default-src 'self'", "frame-ancestors 'none'"} {
				if !strings.Contains(csp, want) {
					t.Errorf("CSP %q lacks %q", csp, want)
				}
			}
			if strings.Contains(csp, "unsafe-eval") {
				t.Errorf("CSP allows unsafe-eval: %q", csp)
			}
			for d := range strings.SplitSeq(csp, ";") {
				if strings.HasPrefix(strings.TrimSpace(d), "script-src") && strings.Contains(d, "unsafe-inline") {
					t.Errorf("script-src allows unsafe-inline: %q", d)
				}
			}
			if r.Header.Get("X-Frame-Options") != "DENY" {
				t.Errorf("X-Frame-Options = %q", r.Header.Get("X-Frame-Options"))
			}
		})
	}
}

func TestUIConditionalGet(t *testing.T) {
	f := newFx(t, withUI(uiFS()))
	first := f.send(req{method: "GET", path: "/"})
	etag := first.Header.Get("ETag")
	r := f.send(req{method: "GET", path: "/", header: http.Header{"If-None-Match": {etag}}})
	if r.Code != 304 || len(r.Body) != 0 {
		t.Errorf("conditional GET = %d with %d body bytes", r.Code, len(r.Body))
	}
	h := f.send(req{method: "HEAD", path: "/"})
	if h.Code != 200 || len(h.Body) != 0 || h.Header.Get("Content-Type") == "" {
		t.Errorf("HEAD = %d, %d body bytes, content-type %q", h.Code, len(h.Body), h.Header.Get("Content-Type"))
	}
}

func TestUIMethodNotAllowed(t *testing.T) {
	f := newFx(t, withUI(uiFS()))
	r := f.send(req{method: "POST", path: "/"})
	if r.Code != 405 || r.Header.Get("Allow") != "GET, HEAD" {
		t.Errorf("POST / = %d, Allow %q", r.Code, r.Header.Get("Allow"))
	}
	if r := f.send(req{method: "POST", path: "/healthz"}); r.Code != 405 {
		t.Errorf("POST /healthz = %d, want 405", r.Code)
	}
}

func TestUIDoesNotShadowAPIOrProbes(t *testing.T) {
	f := newFx(t, withUI(uiFS()))
	if r := f.send(req{method: "GET", path: apiBase + "/keys"}); r.Code != 401 || !strings.Contains(r.Header.Get("Content-Type"), "json") {
		t.Errorf("unauthenticated keys = %d %q", r.Code, r.Header.Get("Content-Type"))
	}
	if r := f.send(req{method: "GET", path: apiBase + "/nope", token: f.token}); r.Code != 404 || isHTML(r) || !strings.Contains(r.Header.Get("Content-Type"), "json") {
		t.Errorf("unknown api path = %d %q", r.Code, r.Header.Get("Content-Type"))
	}
	if r := f.send(req{method: "GET", path: "/healthz"}); r.Code != 200 || isHTML(r) {
		t.Errorf("/healthz = %d", r.Code)
	}
	if r := f.send(req{method: "GET", path: apiBase + "/openapi.yaml"}); r.Code != 200 || !strings.Contains(r.Header.Get("Content-Type"), "yaml") {
		t.Errorf("openapi = %d %q", r.Code, r.Header.Get("Content-Type"))
	}
}

func TestUIUnbuilt(t *testing.T) {
	f := newFx(t, withUI(fstest.MapFS{".gitkeep": {}}))
	r := f.send(req{method: "GET", path: "/"})
	if r.Code != 503 || !strings.Contains(string(r.Body), "make build-ui") {
		t.Errorf("/ = %d %q", r.Code, r.Body)
	}
	if r := f.send(req{method: "GET", path: "/assets/x.js"}); r.Code != 404 {
		t.Errorf("/assets/x.js = %d, want 404", r.Code)
	}
	if r := f.send(req{method: "GET", path: apiBase + "/auth/me", token: f.token}); r.Code != 200 {
		t.Errorf("API with unbuilt UI = %d, want 200", r.Code)
	}
	if !strings.Contains(f.logs.String(), "admin ui is not built") {
		t.Errorf("no unbuilt warning in logs: %s", f.logs.String())
	}
}

func TestUINotMountedWithoutStore(t *testing.T) {
	h := admin.NewHandler(admin.Deps{Ready: health.NewReadiness(), UI: uiFS(), Logger: slog.New(slog.DiscardHandler)})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/", nil))
	if rec.Code != 404 {
		t.Errorf("GET / without a store = %d, want 404", rec.Code)
	}
}

func TestUIServesFromMemoryTable(t *testing.T) {
	fsys := uiFS()
	f := newFx(t, withUI(fsys))
	fsys["index.html"] = &fstest.MapFile{Data: []byte("changed")}
	if r := f.send(req{method: "GET", path: "/"}); string(r.Body) != indexHTML {
		t.Errorf("response changed after the file did: %q", r.Body)
	}
}

func TestUIAPIClientIsCurrent(t *testing.T) {
	spec, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := os.ReadFile("../../ui/src/api/openapi.sha256")
	if err != nil {
		t.Fatalf("read stamp: %v (run make ui-api)", err)
	}
	sum := sha256.Sum256(spec)
	if got := strings.TrimSpace(string(stamp)); got != hex.EncodeToString(sum[:]) {
		t.Errorf("ui/src/api/schema.d.ts was generated from a different openapi.yaml: run make ui-api")
	}
}

var (
	reSrc        = regexp.MustCompile(`(?:src|href)="(/assets/[^"]+)"`)
	reInlineJS   = regexp.MustCompile(`<script(?:\s[^>]*)?>`)
	reScriptSrc  = regexp.MustCompile(`\ssrc=`)
	reRootDiv    = `<div id="root">`
	requireBuilt = func() bool { return os.Getenv("ZW_REQUIRE_UI") == "1" }
)

func TestEmbeddedUIBuilt(t *testing.T) {
	f := newFx(t) // Deps.UI == nil: the embedded build
	r := f.send(req{method: "GET", path: "/"})
	if r.Code == 503 {
		if requireBuilt() {
			t.Fatal("ZW_REQUIRE_UI=1 but the UI is not built into this binary: run make ui")
		}
		if !strings.Contains(string(r.Body), "make build-ui") {
			t.Errorf("503 without the notice: %q", r.Body)
		}
		t.Log("embedded UI state: NOT built (503 notice)")
		return
	}
	t.Log("embedded UI state: built")
	if r.Code != 200 || !isHTML(r) || !strings.Contains(string(r.Body), reRootDiv) {
		t.Fatalf("/ = %d %q", r.Code, r.Header.Get("Content-Type"))
	}
	for _, tag := range reInlineJS.FindAllString(string(r.Body), -1) {
		if !reScriptSrc.MatchString(tag) {
			t.Errorf("inline script tag %q would be blocked by the CSP", tag)
		}
	}
	refs := reSrc.FindAllStringSubmatch(string(r.Body), -1)
	if len(refs) == 0 {
		t.Fatal("index.html references no /assets/ files")
	}
	for _, m := range refs {
		a := f.send(req{method: "GET", path: m[1]})
		if a.Code != 200 || !strings.Contains(a.Header.Get("Cache-Control"), "immutable") {
			t.Errorf("%s = %d, cache %q", m[1], a.Code, a.Header.Get("Cache-Control"))
		}
		want := "text/javascript"
		if strings.HasSuffix(m[1], ".css") {
			want = "text/css"
		}
		if !strings.HasPrefix(a.Header.Get("Content-Type"), want) {
			t.Errorf("%s content-type = %q, want %s", m[1], a.Header.Get("Content-Type"), want)
		}
	}
}
