package router

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/pkg/gwerr"
)

// world is a seeded SQLite store with two orgs, from which tests build real
// snapshots.
type world struct {
	t        testing.TB
	st       *sqlite.Store
	dec      *secrets.Cipher
	orgA     string
	orgB     string
	provs    map[string]store.Provider // org+"/"+slug
	version  uint64
	lastSnap *snapshot.Snapshot
}

func newWorld(t testing.TB) *world {
	t.Helper()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i + 3)
	}
	mk, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(b))
	if err != nil {
		t.Fatal(err)
	}
	dec, err := secrets.NewCipher(mk)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, st: st, dec: dec, provs: map[string]store.Provider{}}
	a, err := st.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"})
	must(t, err)
	o, err := st.CreateOrg(t.Context(), store.Org{Slug: "other", Name: "Other"})
	must(t, err)
	w.orgA, w.orgB = a.ID, o.ID
	return w
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// model creates provider/model slug in org (provider on first use).
func (w *world) model(org, slug string, enabled bool) {
	w.t.Helper()
	prov, name, ok := snapshot.SplitSlug(slug)
	if !ok {
		w.t.Fatalf("bad slug %q", slug)
	}
	p, have := w.provs[org+"/"+prov]
	if !have {
		var err error
		p, err = w.st.CreateProvider(w.t.Context(), store.Provider{OrgID: org, Slug: prov, Type: "openai-compatible", Name: prov, BaseURL: "http://127.0.0.1:1/v1", Enabled: true})
		must(w.t, err)
		w.provs[org+"/"+prov] = p
	}
	_, err := w.st.CreateModel(w.t.Context(), store.Model{ProviderID: p.ID, Name: name, UpstreamID: name, Enabled: enabled})
	must(w.t, err)
}

func (w *world) disableProvider(org, slug string) {
	w.t.Helper()
	p := w.provs[org+"/"+slug]
	p.Enabled = false
	_, err := w.st.UpdateProvider(w.t.Context(), p)
	must(w.t, err)
}

func (w *world) config(org, name, body string) string {
	w.t.Helper()
	c, err := w.st.CreateConfig(w.t.Context(), store.Config{OrgID: org, Name: name, Body: json.RawMessage(body)})
	must(w.t, err)
	return c.ID
}

// mustCfg returns the stored config id with its body replaced, for UpdateConfig.
func mustCfg(t testing.TB, w *world, id, body string) store.Config {
	t.Helper()
	c, err := w.st.GetConfig(t.Context(), id)
	must(t, err)
	c.Body = json.RawMessage(body)
	return c
}

func (w *world) alias(org, name, cfgID string) {
	w.t.Helper()
	_, err := w.st.CreateAlias(w.t.Context(), store.Alias{OrgID: org, Name: name, ConfigID: cfgID})
	must(w.t, err)
}

// snap builds a fresh snapshot with the next version number.
func (w *world) snap() *snapshot.Snapshot {
	w.t.Helper()
	w.version++
	s, err := snapshot.Build(context.Background(), w.st, w.dec, w.version, time.Now())
	must(w.t, err)
	w.lastSnap = s
	return s
}

func (w *world) key(org, cfgID string) *snapshot.Key {
	return &snapshot.Key{ID: "key_1", OrgID: org, ConfigID: cfgID}
}

// denyList is a Denier over exact slugs and "provider/*" globs.
type denyList []string

func (d denyList) TargetDenied(slug string) bool {
	for _, p := range d {
		if matchGlob(p, slug) {
			return true
		}
	}
	return false
}

func matchGlob(p, s string) bool {
	if len(p) > 0 && p[len(p)-1] == '*' {
		return len(s) >= len(p)-1 && s[:len(p)-1] == p[:len(p)-1]
	}
	return p == s
}

// scriptRand returns the draws in order and repeats the last one.
func scriptRand(draws ...float64) func() float64 {
	i := 0
	return func() float64 {
		v := draws[min(i, len(draws)-1)]
		i++
		return v
	}
}

// sleepRecorder records requested sleeps without waiting.
type sleepRecorder struct{ ms []int64 }

func (s *sleepRecorder) sleep(ctx context.Context, d time.Duration) error {
	s.ms = append(s.ms, d.Milliseconds())
	return ctx.Err()
}

func httpErr(status int, retryAfter time.Duration) error {
	e := gwerr.FromStatus(status, nil, "", "")
	e.RetryAfter = retryAfter
	return e
}
