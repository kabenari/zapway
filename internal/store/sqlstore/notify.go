package sqlstore

import (
	"context"
	"sync"
)

// notifier fans a change signal out to subscribers. Each subscriber channel
// has capacity 1 and sends never block: when the buffer is full the signal is
// dropped, because the pending one already guarantees a rebuild. A
// subscriber's own context owns its lifetime, so no goroutine is spawned here.
type notifier struct {
	mu     sync.Mutex
	subs   map[chan struct{}]struct{}
	closed bool
}

func newNotifier() *notifier {
	return &notifier{subs: make(map[chan struct{}]struct{})}
}

// subscribe registers a subscriber. The channel is closed when ctx is done or
// the notifier is closed. If either already holds, it is returned closed.
func (n *notifier) subscribe(ctx context.Context) <-chan struct{} {
	ch := make(chan struct{}, 1)
	n.mu.Lock()
	if n.closed || ctx.Err() != nil {
		n.mu.Unlock()
		close(ch)
		return ch
	}
	n.subs[ch] = struct{}{}
	n.mu.Unlock()

	context.AfterFunc(ctx, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		if _, ok := n.subs[ch]; ok {
			delete(n.subs, ch)
			close(ch)
		}
	})
	return ch
}

// signal does a non-blocking send to every subscriber.
func (n *notifier) signal() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for ch := range n.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// closeAll closes every subscriber channel and rejects later subscriptions.
func (n *notifier) closeAll() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed = true
	for ch := range n.subs {
		delete(n.subs, ch)
		close(ch)
	}
}
