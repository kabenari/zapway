package router

import (
	"errors"
	"slices"
	"time"
)

// Why a headroom group picked as it did.
const (
	RouteBudgetSaver = "budget_saver" // the caller's budget use reached the saver share
	RouteCommitment  = "commitment"   // a commitment or credit with money left
	RouteRoom        = "room"         // what is left of the rate limits
	RouteWeights     = "weights"      // nothing is known about any target
)

// lowRoom is the share of room under which a target goes last.
const lowRoom = 0.05

// Signals is what a headroom pick knows about a target. Both methods read
// memory only.
type Signals interface {
	// Room is the share of l's limits still free, 0 to 1. known is false when
	// there is no fresh information.
	Room(l *Leaf) (room float64, known bool)
	// Commitment reports that the provider has a live commitment or credit with
	// money left, and when it ends.
	Commitment(providerID string) (ends time.Time, ok bool)
}

type nopSignals struct{}

func (nopSignals) Room(*Leaf) (float64, bool)          { return 0, false }
func (nopSignals) Commitment(string) (time.Time, bool) { return time.Time{}, false }

// option is one target of a headroom pick.
type option struct {
	k    *rnode
	room float64 // unknown counts as 1
	ends time.Time
}

// headroomOrder returns the targets in the order to try them, and why the
// first is first. Targets with a commitment come first, earliest end first,
// then the rest, then those under 5% room, then the resting ones. Inside each
// group the order is a random draw by weight times room.
func (rn *run) headroomOrder(cands []*rnode, saved bool) ([]*rnode, string) {
	now := rn.r.now()
	why := RouteWeights
	var committed, roomy, low, resting []option
	for _, k := range cands {
		o := option{k: k, room: 1}
		if room, known := rn.r.signals.Room(k.leaf); known {
			o.room, why = min(max(room, 0), 1), RouteRoom
		}
		var ok bool
		switch {
		case !rn.r.rot.until(k.leaf, now).IsZero():
			resting = append(resting, o)
		case o.room < lowRoom:
			low = append(low, o)
		default:
			if o.ends, ok = rn.r.signals.Commitment(k.leaf.Provider.ID); ok {
				committed = append(committed, o)
			} else {
				roomy = append(roomy, o)
			}
		}
	}
	out := make([]*rnode, 0, len(cands))
	slices.SortStableFunc(committed, func(a, b option) int { return a.ends.Compare(b.ends) })
	first := len(committed) > 0
	for len(committed) > 0 {
		n := 1
		for n < len(committed) && committed[n].ends.Equal(committed[0].ends) {
			n++
		}
		out = rn.draw(out, committed[:n])
		committed = committed[n:]
	}
	out = rn.draw(out, roomy)
	out = rn.draw(out, low)
	slices.SortStableFunc(resting, func(a, b option) int {
		return rn.r.rot.until(a.k.leaf, now).Compare(rn.r.rot.until(b.k.leaf, now))
	})
	for _, o := range resting {
		out = append(out, o.k)
	}
	switch {
	case saved:
		why = RouteBudgetSaver
	case first:
		why = RouteCommitment
	}
	return out, why
}

// draw appends group to out in a random order, each next target picked by
// weight times room, or by weight alone when none has room. It reorders group.
func (rn *run) draw(out []*rnode, group []option) []*rnode {
	for len(group) > 1 {
		sum := 0.0
		for _, o := range group {
			sum += o.k.n.weight * o.room
		}
		share := func(o option) float64 { return o.k.n.weight * o.room }
		if sum <= 0 {
			share = func(o option) float64 { return o.k.n.weight }
			for _, o := range group {
				sum += o.k.n.weight
			}
		}
		x, pick, acc := rn.r.rnd()*sum, len(group)-1, 0.0
		for i, o := range group {
			if acc += share(o); acc > x {
				pick = i
				break
			}
		}
		out = append(out, group[pick].k)
		group = slices.Delete(group, pick, pick+1)
	}
	for _, o := range group {
		out = append(out, o.k)
	}
	return out
}

// headroom serves a headroom group: it tries the targets in headroomOrder
// until one succeeds, resting each that fails, as roundRobin does. Like every
// strategy it runs before the first byte only.
func (rn *run) headroom(n *rnode) (bool, error) {
	cands := make([]*rnode, 0, len(n.kids))
	for _, k := range n.kids {
		if k.n.weight > 0 && rn.healthy(k) {
			cands = append(cands, k)
		}
	}
	if len(cands) == 0 {
		return false, errSkipped
	}
	order, why := rn.headroomOrder(cands, n.saver)
	if rn.res.RouteReason == "" {
		rn.res.RouteReason = why
	}
	var last error
	for _, k := range order {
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
