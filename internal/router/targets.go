package router

import (
	"fmt"

	"github.com/zapway/zapway/internal/snapshot"
)

// AliasTargets returns every leaf slug a config can route to: the root's leaves
// and the leaves of every condition's "then" node, in tree order, de-duplicated.
// It reads the per-snapshot compile cache, so repeated calls cost no parse. An
// invalid config body returns an error wrapping ErrInvalidConfig. A slug is
// returned whether or not it resolves to an enabled model in snap.
func (r *Router) AliasTargets(snap *snapshot.Snapshot, a *snapshot.Alias) ([]string, error) {
	row, ok := snap.Config(a.ConfigID)
	if !ok {
		return nil, fmt.Errorf("%w: config %s not found", ErrInvalidConfig, a.ConfigID)
	}
	c, err := r.cacheFor(snap).get(r, snap, row)
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]struct{}{}
	var walk func(b *bnode)
	walk = func(b *bnode) {
		if b.leaf != nil {
			if _, dup := seen[b.leaf.Slug]; !dup {
				seen[b.leaf.Slug] = struct{}{}
				out = append(out, b.leaf.Slug)
			}
			return
		}
		for _, k := range b.kids {
			walk(k)
		}
	}
	if c.root != nil {
		walk(c.root)
	}
	for _, b := range c.conds {
		walk(b)
	}
	return out, nil
}
