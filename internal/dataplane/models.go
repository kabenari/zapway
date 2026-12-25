package dataplane

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// modelEntry is one element of the GET /v1/models list (the OpenAI shape).
type modelEntry struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

type modelList struct {
	Object string       `json:"object"`
	Data   []modelEntry `json:"data"`
}

// ownedByAlias is the owner reported for an alias.
const ownedByAlias = "gateway"

// unixOrZero is t in Unix seconds, or 0 when t is unset.
func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// invalidAliasWarned dedupes the invalid-config warning per (snapshot version,
// config id). A snapshot rebuild resets it by changing the version.
type invalidAliasWarned struct {
	mu   sync.Mutex
	seen map[invalidAliasKey]struct{}
}

type invalidAliasKey struct {
	version  uint64
	configID string
}

func (w *invalidAliasWarned) first(version uint64, configID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen == nil {
		w.seen = map[invalidAliasKey]struct{}{}
	}
	k := invalidAliasKey{version, configID}
	if _, dup := w.seen[k]; dup {
		return false
	}
	// Bound the set: drop entries of older snapshots when it grows.
	if len(w.seen) >= 1024 {
		for old := range w.seen {
			if old.version != version {
				delete(w.seen, old)
			}
		}
	}
	w.seen[k] = struct{}{}
	return true
}

// serveModels handles GET /v1/models: the slugs and aliases the calling key may
// use, by the D5 listing rule. It reads only the snapshot, takes no admission
// quota and emits no usage event, because it is not inference.
func (h *chatHandler) serveModels(w http.ResponseWriter, r *http.Request) {
	c := &call{h: h, w: asStatusWriter(w), r: r, ri: reqInfoFrom(r.Context()), start: h.now()}
	c.ev.TraceID = traceIDFrom(r.Context())
	snap, key, eff, ok := c.authPolicy()
	if !ok {
		return
	}

	list := modelList{Object: "list", Data: []modelEntry{}}
	for _, ref := range snap.OrgModels(key.OrgID) {
		// A plain slug is listed when it passes allow and is not denied.
		if eff.Listable(ref.Slug, []string{ref.Slug}) {
			list.Data = append(list.Data, modelEntry{ID: ref.Slug, Object: "model", Created: unixOrZero(ref.Model.CreatedAt), OwnedBy: ref.Provider.Slug})
		}
	}
	for _, a := range snap.OrgAliases(key.OrgID) {
		// allow checks the alias name only; deny checks every target. An alias
		// that cannot be served (invalid config, no target resolves) is omitted.
		if eff.CheckRequested(a.Name) != nil {
			continue
		}
		targets, err := h.router.AliasTargets(snap, a)
		if err != nil {
			if h.invalidAliases.first(snap.Version(), a.ConfigID) {
				// The error names the config id, never the body.
				h.log.Warn("alias config invalid; omitted from model list", "org_id", key.OrgID, "alias", a.Name, "config_id", a.ConfigID, "error", err.Error())
			}
			continue
		}
		targets = slices.DeleteFunc(slices.Clone(targets), func(slug string) bool {
			_, _, found := snap.Model(key.OrgID, slug)
			return !found
		})
		if len(targets) == 0 || !eff.Listable(a.Name, targets) {
			continue
		}
		list.Data = append(list.Data, modelEntry{ID: a.Name, Object: "model", Created: unixOrZero(a.CreatedAt), OwnedBy: ownedByAlias})
	}
	slices.SortFunc(list.Data, func(a, b modelEntry) int { return strings.Compare(a.ID, b.ID) })

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(list); err != nil {
		c.reject(apiError{Status: http.StatusInternalServerError, Type: typeAPI, Code: "internal_error", Message: "The model list could not be encoded."})
		return
	}
	hd := c.w.Header()
	hd.Set("Content-Type", "application/json")
	hd.Set("Content-Length", strconv.Itoa(buf.Len()))
	c.w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = c.w.Write(buf.Bytes())
	}
	c.ri.outcome = "ok"
}
