package dataplane

// The exact response cache (WI-36, D6). The lookup runs after authentication,
// the allow list, routing (deny rules, provider budgets) and admission, so a
// hit obeys everything a miss does. Only non-streaming chat and Messages
// replies are cached.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/zapway/zapway/internal/cache"
	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
)

const (
	headerCache = "X-Gw-Cache"
	// TagCache is the usage-event tag of a reply served from the cache; its
	// value is "hit".
	TagCache = "gw.cache"
)

// cachePlan reports whether this request may read and write the cache.
func (c *call) cachePlan(eff *policy.Effective, plan *router.Plan) bool {
	if !plan.Cache().On() || eff.ZeroRetention() || c.source != "" {
		return false
	}
	for _, v := range c.r.Header.Values(headerCache) {
		for d := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(d), "no-store") {
				return false
			}
		}
	}
	return true
}

// cacheKey hashes who may read the reply and everything that decides it. Each
// part is length-prefixed, so no two part lists hash the same bytes.
func (c *call) cacheKey(snap *snapshot.Snapshot, key *snapshot.Key, plan *router.Plan, request ...[]byte) cache.Key {
	h := sha256.New()
	add := func(parts ...[]byte) {
		for _, p := range parts {
			var n [8]byte
			binary.BigEndian.PutUint64(n[:], uint64(len(p)))
			h.Write(n[:])
			h.Write(p)
		}
	}
	str := func(parts ...string) {
		for _, p := range parts {
			add([]byte(p))
		}
	}

	scope, id := router.CacheScopeKey, key.ID
	switch s := plan.Cache().Scope; {
	case s == router.CacheScopeOrg:
		scope, id = s, key.OrgID
	case s == router.CacheScopeTeam && key.TeamID != "":
		scope, id = s, key.TeamID
	}
	str(key.OrgID, scope, id, string(c.ev.Surface), plan.ConfigID())
	if cfg, ok := snap.Config(plan.ConfigID()); ok {
		add(cfg.Body)
	}
	for _, l := range plan.Servable() {
		str(l.Slug, l.Provider.ID, l.Provider.Type, l.Provider.BaseURL, l.Model.UpstreamID)
		add(l.Provider.Settings)
	}
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(c.clamp)) //nolint:gosec // never negative
	add(n[:])
	add(request...)
	return cache.Key(h.Sum(nil))
}

func (c *call) serveCachedChat(snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, plan *router.Plan, req *canonical.ChatRequest) bool {
	if !c.cachePlan(eff, plan) {
		return false
	}
	body, err := json.Marshal(req)
	if err != nil {
		return false // not cacheable; the provider call judges the request
	}
	return c.serveCached(c.cacheKey(snap, key, plan, body), plan)
}

// serveCachedSurface is serveCachedChat for a native-surface request. body and
// header are what would be forwarded.
func (c *call) serveCachedSurface(snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, plan *router.Plan, s canonical.Surface, body []byte, header http.Header) bool {
	// A Responses reply names state held at the provider (D2): never replayed.
	if s != canonical.SurfaceMessages || !c.cachePlan(eff, plan) {
		return false
	}
	k := c.cacheKey(snap, key, plan, body,
		[]byte(strings.Join(header.Values("Anthropic-Version"), "\n")),
		[]byte(strings.Join(header.Values("Anthropic-Beta"), "\n")))
	return c.serveCached(k, plan)
}

// serveCached answers from the cache and reports true, or remembers k so that
// the reply is stored.
func (c *call) serveCached(k cache.Key, plan *router.Plan) bool {
	e, ok := c.h.cache.Get(k)
	if !ok {
		c.cacheAt, c.cacheTTL = &k, plan.Cache().TTL
		c.w.Header().Set(headerCache, "miss")
		return false
	}
	c.ev.ProviderSlug, c.ev.Model = e.Provider, e.Model
	c.ri.provider, c.ri.model = e.Provider, e.Model
	c.ev.Usage = canonical.Usage{
		PromptTokens: e.PromptTokens, CompletionTokens: e.CompletionTokens, TotalTokens: e.TotalTokens,
		CachedTokens: e.CachedTokens, CacheCreationTokens: e.CacheCreationTokens,
	}
	c.ev.UsageSource = telemetry.UsageProvider
	c.ev.CostNanoUSD, c.ev.Priced = 0, true
	// A hit costs nothing but still counts against the token rate limit.
	c.ticket.Settle(max(e.TotalTokens, e.PromptTokens+e.CompletionTokens), 0)

	tags := make(map[string]string, len(c.ev.Tags)+1)
	for name, v := range c.ev.Tags {
		tags[name] = v
	}
	tags[TagCache] = "hit"
	c.ev.Tags = tags

	// The reply may be older than the rules, or another key's.
	body, ok := c.guardOutput(e.Body)
	if !ok {
		return true
	}
	h := c.w.Header()
	h.Set("Content-Type", "application/json")
	h.Set(headerProvider, e.Provider)
	h.Set(headerCost, pricing.FormatUSD(0))
	h.Set(headerCache, "hit")
	c.w.WriteHeader(http.StatusOK)
	if _, err := c.w.Write(body); err != nil {
		c.ev.Outcome = telemetry.OutcomeClientClosed
	} else {
		c.ev.Outcome = telemetry.OutcomeOK
	}
	return true
}

// storeReply caches a successful reply when the request missed. It is called
// after usage is settled.
func (c *call) storeReply(l *router.Leaf, body []byte) {
	if c.cacheAt == nil {
		return
	}
	u := c.ev.Usage
	c.h.cache.Set(*c.cacheAt, cache.Entry{
		Body: body, Provider: l.Provider.Slug, Model: l.Model.Name,
		PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, TotalTokens: u.TotalTokens,
		CachedTokens: u.CachedTokens, CacheCreationTokens: u.CacheCreationTokens,
	}, c.cacheTTL)
}
