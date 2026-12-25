package admin

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"
)

// embeddedDist is the UI build output (internal/admin/dist). On a clone that
// has never run `make ui` it holds only .gitkeep.
//
//go:embed all:dist
var embeddedDist embed.FS

// embeddedUI returns the embedded build rooted at dist.
func embeddedUI() fs.FS {
	sub, err := fs.Sub(embeddedDist, "dist")
	if err != nil {
		return nil
	}
	return sub
}

// uiAsset is one file held in memory with its response headers precomputed.
type uiAsset struct {
	body        []byte
	contentType string
	etag        string
	immutable   bool
}

// contentTypes is explicit so a distroless image without mime.types serves
// the right types.
var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".svg":         "image/svg+xml",
	".ico":         "image/x-icon",
	".png":         "image/png",
	".json":        "application/json",
	".txt":         "text/plain; charset=utf-8",
	".webmanifest": "application/manifest+json",
}

const uiCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; " +
	"base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

const unbuiltNotice = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>zapway admin UI not built</title></head>
<body><h1>The admin UI was not built into this binary.</h1>
<p>Run <code>make build-ui</code> and start the gateway again. The API and probes keep working.</p></body></html>
`

// uiHandler serves the single-page app from an in-memory table.
type uiHandler struct {
	assets map[string]uiAsset
	index  *uiAsset // nil when the UI is not built
}

// newUIHandler reads every file under fsys once and serves them as a
// single-page app. It never touches fsys again, so a request does no file I/O.
// A walk error is logged and treated as "not built".
func newUIHandler(fsys fs.FS, log *slog.Logger) http.Handler {
	h := &uiHandler{assets: map[string]uiAsset{}}
	if fsys != nil {
		err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || d.Name() == ".gitkeep" {
				return nil
			}
			b, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			ct := contentTypes[strings.ToLower(path.Ext(p))]
			if ct == "" {
				ct = "application/octet-stream"
			}
			h.assets[p] = uiAsset{
				body: b, contentType: ct,
				etag:      `"` + hex.EncodeToString(sum[:8]) + `"`,
				immutable: strings.HasPrefix(p, "assets/"),
			}
			return nil
		})
		if err != nil {
			log.Error("admin ui: reading build failed; serving the not-built notice", "err", err)
			h.assets = map[string]uiAsset{}
		}
	}
	if a, ok := h.assets["index.html"]; ok {
		h.index = &a
	}
	return h
}

// uiBuilt reports whether the handler holds an index.html.
func uiBuilt(h http.Handler) bool {
	u, ok := h.(*uiHandler)
	return ok && u.index != nil
}

func setUIHeaders(h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Security-Policy", uiCSP)
}

func (h *uiHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setUIHeaders(w.Header())
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if h.index == nil {
		if name == "" || !strings.Contains(path.Base(name), ".") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			if r.Method != http.MethodHead {
				_, _ = w.Write([]byte(unbuiltNotice))
			}
			return
		}
		http.NotFound(w, r)
		return
	}
	if name == "" {
		name = "index.html"
	}
	a, ok := h.assets[name]
	switch {
	case ok:
	case strings.HasPrefix(r.URL.Path, "/api/"), strings.Contains(path.Base(name), "."):
		http.NotFound(w, r)
		return
	default:
		a = *h.index
	}
	w.Header().Set("Content-Type", a.contentType)
	w.Header().Set("ETag", a.etag)
	if a.immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(a.body))
}
