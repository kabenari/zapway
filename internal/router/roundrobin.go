package router

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

const (
	// defaultRest is how long a failed deployment rests when the provider sent
	// no Retry-After.
	defaultRest = 30 * time.Second
	// maxRest caps a provider's Retry-After.
	maxRest = time.Minute
	// maxRotations bounds the rotation table. Reaching it restarts every
	// rotation, which costs only one uneven cycle.
	maxRotations = 1024
)

// deployment identifies one upstream model behind one provider, the unit that
// rests. It is shared by every name that routes to it.
type deployment struct{ providerID, upstreamID string }

func deploymentOf(l *Leaf) deployment { return deployment{l.Provider.ID, l.Model.UpstreamID} }

// rotations holds the round-robin state of one Router. It is per process and
// survives snapshot rebuilds, because nothing in it points into a snapshot.
type rotations struct {
	mu sync.Mutex
	// current is the smooth weighted round-robin state of one candidate set.
	current map[string][]float64
	resting map[deployment]time.Time
}

// pick advances the smooth weighted round robin over cands and returns the
// index of the winner. Every candidate has a weight above 0.
func (t *rotations) pick(cands []*rnode) int {
	var sig strings.Builder
	for _, k := range cands {
		d := deploymentOf(k.leaf)
		sig.WriteString(d.providerID)
		sig.WriteByte(0)
		sig.WriteString(d.upstreamID)
		sig.WriteByte(0)
		sig.WriteString(strconv.FormatFloat(k.n.weight, 'g', -1, 64))
		sig.WriteByte(0)
	}
	key := sig.String()

	t.mu.Lock()
	defer t.mu.Unlock()
	cur := t.current[key]
	if cur == nil {
		if t.current == nil || len(t.current) >= maxRotations {
			t.current = map[string][]float64{}
		}
		cur = make([]float64, len(cands))
		t.current[key] = cur
	}
	best, total := 0, 0.0
	for i, k := range cands {
		cur[i] += k.n.weight
		total += k.n.weight
		if cur[i] > cur[best] {
			best = i
		}
	}
	cur[best] -= total
	return best
}

// until returns when l's rest ends, or the zero time if it is not resting.
func (t *rotations) until(l *Leaf, now time.Time) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := deploymentOf(l)
	end, ok := t.resting[d]
	if ok && !end.After(now) {
		delete(t.resting, d)
		return time.Time{}
	}
	return end
}

// rest makes l rest after err.
func (t *rotations) rest(l *Leaf, err error, now time.Time) {
	d := defaultRest
	var ge *gwerr.Error
	if errors.As(err, &ge) && ge != nil && ge.RetryAfter > 0 {
		d = min(ge.RetryAfter, maxRest)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.resting == nil {
		t.resting = map[deployment]time.Time{}
	}
	t.resting[deploymentOf(l)] = now.Add(d)
}

// wake ends l's rest.
func (t *rotations) wake(l *Leaf) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.resting, deploymentOf(l))
}

// order returns the deployments of one request in the order to try them: the
// rotation's pick, the other ready ones after it, then the resting ones,
// soonest to recover first.
func (rn *run) order(cands []*rnode) []*rnode {
	now := rn.r.now()
	type waiting struct {
		k     *rnode
		until time.Time
	}
	ready := make([]*rnode, 0, len(cands))
	var resting []waiting
	for _, k := range cands {
		if until := rn.r.rot.until(k.leaf, now); !until.IsZero() {
			resting = append(resting, waiting{k, until})
		} else {
			ready = append(ready, k)
		}
	}
	out := make([]*rnode, 0, len(cands))
	if len(ready) > 0 {
		i := rn.r.rot.pick(ready)
		out = append(append(out, ready[i:]...), ready[:i]...)
	}
	slices.SortStableFunc(resting, func(a, b waiting) int { return cmp.Compare(a.until.UnixNano(), b.until.UnixNano()) })
	for _, w := range resting {
		out = append(out, w.k)
	}
	return out
}

// roundRobin serves a group of deployments: it tries them in order until one
// succeeds, resting each that fails. Like every strategy it runs before the
// first byte only. A bad_request stops it: another deployment cannot help.
func (rn *run) roundRobin(n *rnode) (bool, error) {
	cands := make([]*rnode, 0, len(n.kids))
	for _, k := range n.kids {
		if k.n.weight > 0 && rn.healthy(k) {
			cands = append(cands, k)
		}
	}
	if len(cands) == 0 {
		return false, errSkipped
	}
	var last error
	for _, k := range rn.order(cands) {
		if rn.ctx.Err() != nil {
			break
		}
		ok, err := rn.exec(k)
		if ok {
			rn.r.rot.wake(k.leaf)
			return true, nil
		}
		if errors.Is(err, errSkipped) {
			continue
		}
		last = err
		if rn.client.Err() != nil || !fallbackEligible(err, nil) {
			return false, err
		}
		if !notSent(err) {
			rn.r.rot.rest(k.leaf, err, rn.r.now())
		}
	}
	if last == nil {
		return false, errSkipped
	}
	return false, last
}
