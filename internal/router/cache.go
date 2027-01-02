package router

import (
	"sync"
	"sync/atomic"

	"github.com/zapway/zapway/internal/snapshot"
)

// bnode is a config node bound to one snapshot: a leaf carries the model and
// provider its slug resolves to (nil when it does not).
type bnode struct {
	n     *node
	leaf  *Leaf
	kids  []*bnode
	saver *bnode // the bound saver model of a headroom group
}

// compiled is one config parsed and bound against one snapshot.
type compiled struct {
	cfg   *Config
	root  *bnode   // nil when the config has only conditions
	conds []*bnode // parallel to cfg.conds
}

// match returns the node v is routed by: the first matching condition's, else
// the root's, which may be nil. matched is the condition's index or -1.
func (c *compiled) match(v reqView) (*bnode, int) {
	for i := range c.cfg.conds {
		if c.cfg.conds[i].match(v) {
			return c.conds[i], i
		}
	}
	return c.root, -1
}

type entry struct {
	c   *compiled
	err error
}

// ccache holds the compiled configs of one snapshot, keyed by config ID. A bad
// body is cached too, so it costs one parse per snapshot.
type ccache struct {
	snap   *snapshot.Snapshot
	m      sync.Map // config ID -> entry
	parses atomic.Int64
}

// cacheFor returns the cache for snap. A newer snapshot replaces the current
// cache; an older one gets a throwaway cache, so the shared one never rewinds.
func (r *Router) cacheFor(snap *snapshot.Snapshot) *ccache {
	for {
		cur := r.cur.Load()
		if cur != nil && cur.snap == snap {
			return cur
		}
		if cur != nil && snap.Version() < cur.snap.Version() {
			return &ccache{snap: snap}
		}
		next := &ccache{snap: snap}
		if r.cur.CompareAndSwap(cur, next) {
			return next
		}
	}
}

func (c *ccache) get(r *Router, snap *snapshot.Snapshot, row *snapshot.Config) (*compiled, error) {
	if v, ok := c.m.Load(row.ID); ok {
		e := v.(entry)
		return e.c, e.err
	}
	c.parses.Add(1)
	var e entry
	cfg, err := Parse(row.Body)
	if err != nil {
		e.err = err
	} else {
		e.c = bind(r, snap, row, cfg)
	}
	v, _ := c.m.LoadOrStore(row.ID, e)
	e = v.(entry)
	return e.c, e.err
}

func bind(r *Router, snap *snapshot.Snapshot, row *snapshot.Config, cfg *Config) *compiled {
	var walk func(n *node) *bnode
	walk = func(n *node) *bnode {
		b := &bnode{n: n}
		if n.slug != "" {
			l := &Leaf{Slug: n.slug}
			l.Model, l.Provider, _ = snap.Model(row.OrgID, n.slug)
			if l.Model == nil {
				r.log.Warn("config references unknown model", "config_id", row.ID, "slug", n.slug)
			}
			b.leaf = l
			return b
		}
		for _, k := range n.kids {
			b.kids = append(b.kids, walk(k))
		}
		if n.saver != nil {
			b.saver = walk(n.saver.leaf)
		}
		return b
	}
	c := &compiled{cfg: cfg}
	if cfg.root != nil {
		c.root = walk(cfg.root)
	}
	for i := range cfg.conds {
		c.conds = append(c.conds, walk(cfg.conds[i].then))
	}
	return c
}
