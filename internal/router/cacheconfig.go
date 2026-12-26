package router

import "time"

// Cache scopes: who may read an entry (D6).
const (
	CacheScopeKey  = "key"
	CacheScopeTeam = "team"
	CacheScopeOrg  = "org"
)

const (
	defaultCacheTTLSeconds = 600
	maxCacheTTLSeconds     = 24 * 60 * 60
)

// Cache is a config's response cache setting. The zero value is off.
type Cache struct {
	TTL   time.Duration // 0: off; never above 24h
	Scope string        // CacheScopeKey, CacheScopeTeam or CacheScopeOrg
}

// On reports whether responses may be cached.
func (c Cache) On() bool { return c.TTL > 0 }

type wireCache struct {
	Mode  string `json:"mode"`
	TTLS  *int64 `json:"ttl_s"`
	Scope string `json:"scope"`
}

func parseCache(w *wireCache) (Cache, error) {
	if w == nil {
		return Cache{}, nil
	}
	c := Cache{Scope: w.Scope}
	switch c.Scope {
	case "":
		c.Scope = CacheScopeKey
	case CacheScopeKey, CacheScopeTeam, CacheScopeOrg:
	default:
		return Cache{}, bad("cache.scope", "unknown scope")
	}
	ttl := int64(defaultCacheTTLSeconds)
	if w.TTLS != nil {
		if *w.TTLS < 1 {
			return Cache{}, bad("cache.ttl_s", "out of range")
		}
		ttl = min(*w.TTLS, maxCacheTTLSeconds)
	}
	switch w.Mode {
	case "":
		return Cache{}, nil
	case "simple":
		c.TTL = time.Duration(ttl) * time.Second
		return c, nil
	}
	return Cache{}, bad("cache.mode", "unknown mode")
}
