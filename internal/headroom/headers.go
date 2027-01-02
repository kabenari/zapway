// Package headroom keeps in memory what headroom routing (WI-86) picks by: the
// rate limit headers of provider replies, and the money already committed to a
// provider. Everything read on the request path is read from memory.
//
// Like the limits of WI-84 it counts per process; the headers show what other
// replicas used.
package headroom

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/credpool"
)

const (
	// staleAfter is the longest a reply's counts are believed.
	staleAfter = time.Minute
	// maxEntries bounds the table: one entry per provider, model and key.
	maxEntries = 4096
	// maxCount and maxHeader bound what a reply's header may say.
	maxCount  = 1_000_000_000_000
	maxHeader = 64
)

// Dimensions a provider counts.
const (
	dimRequests = iota
	dimTokens
	dimInputTokens
	dimOutputTokens
	dims
)

// headerNames are the limit, remaining and reset headers of each dimension, in
// the OpenAI form and the Anthropic form.
var headerNames = [dims][][3]string{
	dimRequests: {
		{"X-Ratelimit-Limit-Requests", "X-Ratelimit-Remaining-Requests", "X-Ratelimit-Reset-Requests"},
		{"Anthropic-Ratelimit-Requests-Limit", "Anthropic-Ratelimit-Requests-Remaining", "Anthropic-Ratelimit-Requests-Reset"},
	},
	dimTokens: {
		{"X-Ratelimit-Limit-Tokens", "X-Ratelimit-Remaining-Tokens", "X-Ratelimit-Reset-Tokens"},
		{"Anthropic-Ratelimit-Tokens-Limit", "Anthropic-Ratelimit-Tokens-Remaining", "Anthropic-Ratelimit-Tokens-Reset"},
	},
	dimInputTokens:  {{"Anthropic-Ratelimit-Input-Tokens-Limit", "Anthropic-Ratelimit-Input-Tokens-Remaining", "Anthropic-Ratelimit-Input-Tokens-Reset"}},
	dimOutputTokens: {{"Anthropic-Ratelimit-Output-Tokens-Limit", "Anthropic-Ratelimit-Output-Tokens-Remaining", "Anthropic-Ratelimit-Output-Tokens-Reset"}},
}

type entryKey struct{ provider, model, credential string }

// count is one dimension as a reply reported it.
type count struct {
	limit, remaining int64
	until            time.Time // stale from then on; zero: never seen
}

type entry struct {
	counts [dims]count
	// started is the requests sent since the counts were seen.
	started int64
}

// fresh reports whether any count of e is still believed.
func (e *entry) fresh(now time.Time) bool {
	for _, c := range e.counts {
		if now.Before(c.until) {
			return true
		}
	}
	return false
}

// table holds the newest counts of each provider, model and key.
type table struct {
	mu sync.Mutex
	m  map[entryKey]*entry
}

// sent counts one request about to leave.
func (t *table) sent(k entryKey) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.m[k]; e != nil {
		e.started++
	}
}

// observe replaces the counts of k with what h reports. A reply without any
// usable header changes nothing.
func (t *table) observe(k entryKey, h http.Header, now time.Time) {
	var next entry
	found := false
	for d, forms := range headerNames {
		for _, names := range forms {
			if c, ok := parseCount(h.Get(names[0]), h.Get(names[1]), h.Get(names[2]), now); ok {
				next.counts[d], found = c, true
				break
			}
		}
	}
	if !found {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.m[k]; !ok && len(t.m) >= maxEntries {
		for old, e := range t.m {
			if !e.fresh(now) {
				delete(t.m, old)
			}
		}
		if len(t.m) >= maxEntries {
			return
		}
	}
	if t.m == nil {
		t.m = map[entryKey]*entry{}
	}
	t.m[k] = &next
}

// room is the lowest share left among the fresh counts of k. known is false
// without any.
func (t *table) room(k entryKey, now time.Time) (room float64, known bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.m[k]
	if e == nil {
		return 1, false
	}
	room = 1
	for d, c := range e.counts {
		if !now.Before(c.until) {
			continue
		}
		left := c.remaining
		if d == dimRequests {
			left = max(left-e.started, 0)
		}
		room, known = min(room, float64(left)/float64(c.limit)), true
	}
	return room, known
}

// parseCount checks one dimension's headers. A limit or remaining count that
// is not a whole number within bounds, or a remaining count above the limit,
// drops the dimension. The count is believed for a minute at most, and less
// when its reset comes first.
func parseCount(limit, remaining, reset string, now time.Time) (count, bool) {
	number := func(s string) (int64, bool) {
		if s == "" || len(s) > maxHeader {
			return 0, false
		}
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil && n >= 0 && n <= maxCount
	}
	l, okL := number(limit)
	r, okR := number(remaining)
	if !okL || !okR || l == 0 || r > l {
		return count{}, false
	}
	until := now.Add(staleAfter)
	if at, ok := parseReset(reset, now); ok && at.Before(until) {
		until = at
	}
	return count{limit: l, remaining: r, until: until}, true
}

// parseReset reads a reset header: a duration such as "6m0s", a number of
// seconds, or a time in RFC 3339.
func parseReset(s string, now time.Time) (time.Time, bool) {
	if s == "" || len(s) > maxHeader {
		return time.Time{}, false
	}
	if at, err := time.Parse(time.RFC3339, s); err == nil {
		return at, true
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		secs, ferr := strconv.ParseFloat(s, 64)
		// The comparison is false for NaN.
		if ferr != nil || !(secs >= 0 && secs <= staleAfter.Seconds()) {
			return time.Time{}, false
		}
		d = time.Duration(secs * float64(time.Second))
	}
	if d < 0 {
		return time.Time{}, false
	}
	return now.Add(d), true
}

type tagKey struct{}

// tag names the upstream deployment a request goes to.
type tag struct{ provider, model string }

// Watch marks the calls made with the returned context as going to the
// upstream model of a provider, so Transport reads their replies. It gives the
// context a credential choice when it has none, to learn which key was used.
func Watch(ctx context.Context, providerID, upstreamModel string) context.Context {
	if credpool.ChoiceFrom(ctx) == nil {
		ctx = credpool.WithChoice(ctx, &credpool.Choice{})
	}
	return context.WithValue(ctx, tagKey{}, tag{providerID, upstreamModel})
}

// Transport wraps next: it reads the rate limit headers of the calls Watch
// marked. Other calls pass straight through.
func (t *Tracker) Transport(next http.RoundTripper) http.RoundTripper {
	return watcher{t: t, next: next}
}

type watcher struct {
	t    *Tracker
	next http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (w watcher) RoundTrip(r *http.Request) (*http.Response, error) {
	g, ok := r.Context().Value(tagKey{}).(tag)
	if !ok {
		return w.next.RoundTrip(r)
	}
	k := entryKey{provider: g.provider, model: g.model}
	if c := credpool.ChoiceFrom(r.Context()); c != nil {
		k.credential = c.ID
	}
	w.t.headers.sent(k)
	resp, err := w.next.RoundTrip(r)
	if err == nil {
		w.t.headers.observe(k, resp.Header, w.t.now())
	}
	return resp, err
}
