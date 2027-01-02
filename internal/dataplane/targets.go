package dataplane

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/zapway/zapway/internal/credpool"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/pkg/provider"
)

// settingsAuthMode is the reserved top-level Settings key that selects the
// provider's auth mode. The snapshot has no auth-mode field (plan Risk 2).
const settingsAuthMode = "auth_mode"

// target is a live provider built from one snapshot provider row.
type target struct {
	p        provider.Provider
	embedder provider.Embedder // p's Embedder assertion, done once at build; nil when not implemented
	// messages and responses are p's native (D1) assertions, and nativeModel
	// its optional per-model filter; all nil when not implemented.
	messages    provider.MessagesNative
	responses   provider.ResponsesNative
	nativeModel provider.NativeModelFilter
	// The audio and decision assertions; nil when not implemented.
	speaker     provider.Speaker
	transcriber provider.Transcriber
	decider     provider.Decider
	manifest    provider.Manifest
	slug        string // provider slug, for x-gw-provider
	typ         string
	initErr     error // cached build failure; requests get 502 provider_misconfigured
	tr          *http.Transport
	// pool is the credential pool the adapter was given.
	pool *credpool.Pool
	fp   string // fingerprint of everything that shapes the target
}

// set holds the targets built for one snapshot version, keyed by the
// snapshot's own *Provider pointer so the hot path hashes nothing.
type set struct {
	version uint64
	mu      sync.RWMutex
	m       map[*snapshot.Provider]*target
}

// targets builds providers lazily from snapshot rows and keeps them across
// snapshot rebuilds while their fingerprint is unchanged.
type targets struct {
	reg  *provider.Registry
	opts Options
	log  *slog.Logger

	cur atomic.Pointer[set]

	mu   sync.Mutex // serialises builds; guards byID
	byID map[string]*target

	// watch wraps a target's transport to read its replies' rate limit
	// headers (WI-86).
	watch func(http.RoundTripper) http.RoundTripper
}

func newTargets(reg *provider.Registry, opts Options, log *slog.Logger) *targets {
	return &targets{reg: reg, opts: opts, log: log, byID: map[string]*target{}}
}

// setFor returns the set for snapshot version v. A request that still holds an
// older snapshot than the current set gets a throwaway set, so the cache never
// moves backwards.
func (t *targets) setFor(v uint64) *set {
	for {
		cur := t.cur.Load()
		switch {
		case cur != nil && cur.version == v:
			return cur
		case cur != nil && cur.version > v:
			return &set{version: v, m: map[*snapshot.Provider]*target{}}
		}
		next := &set{version: v, m: map[*snapshot.Provider]*target{}}
		if t.cur.CompareAndSwap(cur, next) {
			return next
		}
	}
}

// get returns the target for p in snap, building it on first use.
func (t *targets) get(snap *snapshot.Snapshot, p *snapshot.Provider) *target {
	s := t.setFor(snap.Version())
	s.mu.RLock()
	tg := s.m[p]
	s.mu.RUnlock()
	if tg != nil {
		return tg
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	s.mu.RLock()
	tg = s.m[p]
	s.mu.RUnlock()
	if tg != nil {
		return tg
	}

	fp := fingerprint(p)
	old := t.byID[p.ID]
	if old != nil && old.fp == fp {
		tg = old
	} else {
		tg = t.build(p, fp)
		t.byID[p.ID] = tg
		if old != nil && old.tr != nil {
			// In-flight requests on the old target finish undisturbed; only
			// idle connections are dropped.
			old.tr.CloseIdleConnections()
		}
	}
	s.mu.Lock()
	s.m[p] = tg
	s.mu.Unlock()
	return tg
}

// fingerprint hashes everything that shapes a target. Secrets are only hashed.
func fingerprint(p *snapshot.Provider) string {
	h := sha256.New()
	field := func(b []byte) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(b)))
		h.Write(n[:])
		h.Write(b)
	}
	field([]byte(p.Type))
	field([]byte(p.Slug))
	field([]byte(p.BaseURL))
	field(p.Settings)
	for _, c := range p.Credentials {
		field([]byte(c.ID))
		field([]byte(strconv.Itoa(c.Weight)))
		sum := sha256.Sum256([]byte(c.Secret.Reveal()))
		field(sum[:])
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (t *targets) build(p *snapshot.Provider, fp string) *target {
	tg := &target{slug: p.Slug, typ: p.Type, fp: fp}
	prov, err := t.reg.New(p.Type)
	if err != nil {
		tg.initErr = err
		t.logInitFailure(p, err)
		return tg
	}
	tg.p = prov
	tg.embedder, _ = prov.(provider.Embedder)
	tg.messages, _ = prov.(provider.MessagesNative)
	tg.responses, _ = prov.(provider.ResponsesNative)
	tg.nativeModel, _ = prov.(provider.NativeModelFilter)
	tg.speaker, _ = prov.(provider.Speaker)
	tg.transcriber, _ = prov.(provider.Transcriber)
	tg.decider, _ = prov.(provider.Decider)
	tg.manifest = prov.Manifest()

	tg.tr = t.transport()
	pool := make([]provider.Credential, 0, len(p.Credentials))
	for _, c := range p.Credentials {
		pool = append(pool, provider.Credential{ID: c.ID, Label: c.Label, Secret: c.Secret, Weight: c.Weight})
	}
	cfg, err := buildConfig(p, tg.manifest)
	if err != nil {
		tg.initErr = err
		t.logInitFailure(p, err)
		return tg
	}
	// A row saved before this rule, or written another way, is refused here.
	if mode, ok := tg.manifest.Mode(cfg.AuthMode); ok {
		if err := t.opts.Guard.CheckIdentity(p.Type, mode.ID, cfg.BaseURL); err != nil {
			tg.initErr = err
			t.logInitFailure(p, err)
			return tg
		}
	}
	cfg.HTTPClient = &http.Client{Transport: tg.tr}
	if t.watch != nil {
		cfg.HTTPClient.Transport = t.watch(tg.tr)
	}
	cfg.Logger = t.log.With("provider", p.Slug)
	po := t.opts.CredentialPool
	po.Provider, po.Logger = p.Slug, t.log
	tg.pool = credpool.New(pool, po)
	if err := prov.Init(cfg, tg.pool); err != nil {
		// Init errors never contain credentials (WI-7).
		tg.initErr = err
		t.logInitFailure(p, err)
	}
	return tg
}

func (t *targets) logInitFailure(p *snapshot.Provider, err error) {
	t.log.Error("provider init failed", "provider", p.Slug, "type", p.Type, "error", err.Error())
}

func (t *targets) transport() *http.Transport {
	// Every new connection is checked against the address guard.
	tr := t.opts.Guard.Transport(t.opts.ConnectTimeout)
	// No ResponseHeaderTimeout: the router's per-attempt context is the one
	// bound, so a config's request_timeout_ms above the server default is not
	// cut short here.
	tr.MaxIdleConnsPerHost = t.opts.MaxIdleConnsPerHost
	tr.MaxIdleConns = 4 * t.opts.MaxIdleConnsPerHost
	return tr
}

// buildConfig turns a snapshot provider into a provider.Config. It reads the
// reserved "auth_mode" settings key, removes it (adapters reject unknown
// settings) and passes it as Config.AuthMode. With no key and no credentials,
// a manifest mode with id "none" is used; otherwise "" selects the manifest's
// first mode.
func buildConfig(p *snapshot.Provider, m provider.Manifest) (provider.Config, error) {
	cfg := provider.Config{ProviderID: p.ID, Slug: p.Slug, BaseURL: p.BaseURL}
	raw := bytes.TrimSpace(p.Settings)
	if len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		var kv map[string]json.RawMessage
		if err := json.Unmarshal(raw, &kv); err != nil {
			return cfg, fmt.Errorf("settings must be a JSON object: %w", provider.ErrInvalidConfig)
		}
		if v, ok := kv[settingsAuthMode]; ok {
			var mode string
			if err := json.Unmarshal(v, &mode); err != nil {
				return cfg, fmt.Errorf("settings auth_mode must be a string: %w", provider.ErrInvalidConfig)
			}
			cfg.AuthMode = mode
			delete(kv, settingsAuthMode)
		}
		if len(kv) > 0 {
			b, err := json.Marshal(kv)
			if err != nil {
				return cfg, fmt.Errorf("settings: %w", err)
			}
			cfg.Settings = b
		}
	}
	if cfg.AuthMode == "" && len(p.Credentials) == 0 {
		if slices.ContainsFunc(m.AuthModes, func(a provider.AuthMode) bool { return a.ID == "none" }) {
			cfg.AuthMode = "none"
		}
	}
	return cfg, nil
}
