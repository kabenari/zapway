// The Hub is the outbox of alerts (WI-85). Producers publish events; the hub
// stores an event and one delivery per channel in one transaction, and a
// dispatcher on every replica claims due deliveries with a lease, sends them
// and records the result. A failing channel neither stops nor repeats another,
// and every replica uses the channels as they are in the database.
package alerts

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// The kinds of alert a channel may take.
const (
	KindBudget        = "budget"
	KindModelWatch    = "model_watch"
	KindSecurity      = "security_finding"
	KindSkillRun      = "skill_run"
	KindProviderDown  = "provider_down"
	KindErrorRate     = "error_rate"
	KindPolicyRequest = "policy_request"
	KindBenchmark     = "benchmark_finished"
	KindCommitment    = "commitment"
)

// Kinds lists every kind.
var Kinds = []string{KindBudget, KindModelWatch, KindSecurity, KindSkillRun,
	KindProviderDown, KindErrorRate, KindPolicyRequest, KindBenchmark, KindCommitment}

// ServerKinds are the kinds the channels set on the server receive.
var ServerKinds = []string{KindBudget, KindModelWatch, KindSkillRun, KindSecurity}

// endingKinds are the kinds that end, which is all PagerDuty may choose.
var endingKinds = []string{KindProviderDown, KindErrorRate, KindBudget,
	KindPolicyRequest, KindSecurity, KindModelWatch, KindCommitment}

// recoveryKinds are the kinds whose end is also told to channels other than
// PagerDuty.
var recoveryKinds = []string{KindProviderDown, KindErrorRate}

// Severities of an event.
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// serverPrefix starts the id of a channel set on the server.
const serverPrefix = "env:"

const (
	// seenEvery is the least time between two writes that keep a lasting
	// problem open.
	seenEvery = time.Minute
	// silence is how long a lasting problem may go unseen before it is over.
	silence = 3 * time.Minute
	// slowSilence is silence for the model watch, whose scan reads every
	// provider's model list and can take minutes.
	slowSilence = 10 * time.Minute
)

// Event is something to tell the channels about.
type Event struct {
	// Key names the event: a one-off event happens once per Key for ever, a
	// lasting problem is one until it is resolved.
	Key, Kind, OrgID, TeamID, Title, Text, Severity string
	Lasting                                         bool
	// Body is the data of the webhook body. For a budget it is the Alert the
	// server's channels receive.
	Body any
}

// Publisher is what producers of alerts use; *Hub is one.
type Publisher interface {
	// Wants reports whether some channel would receive an event.
	Wants(ctx context.Context, orgID, teamID, kind string) (bool, error)
	// Publish stores an event. It is idempotent by Key.
	Publish(ctx context.Context, e Event) error
	// Seen keeps an open lasting problem open. It never opens one.
	Seen(ctx context.Context, orgID, key string) error
}

var _ Publisher = (*Hub)(nil)

// HubOptions configure NewHub. Store is required.
type HubOptions struct {
	Store  store.Alerts
	Cipher *secrets.Cipher // nil: channels with secrets cannot be saved or used
	Guard  *netguard.Guard // nil allows no private host
	// Server are the channels set on the server, from FromEnv.
	Server []Sender
	// Active reports whether the producer of a kind is running. The events of
	// one that is not stay open. Nil means every kind is.
	Active func(ctx context.Context, kind string) bool
	Now    func() time.Time // default time.Now
	Logger *slog.Logger     // default discard
	// PagerDutyURL replaces PagerDuty's address. Tests only.
	PagerDutyURL string
}

// Hub stores events and sends them. It is safe for concurrent use.
type Hub struct {
	o      HubOptions
	client *http.Client
	// smtpRoots verifies mail servers; tests only. Nil means the system roots.
	smtpRoots *tls.Config
	server    map[string]Sender
	started   time.Time
	wake      chan struct{}

	mu   sync.Mutex
	busy map[string]bool      // channels being sent to
	seen map[string]time.Time // when an open event was last written

	cancel context.CancelFunc
	loop   sync.WaitGroup
	sends  sync.WaitGroup
}

// NewHub returns a Hub. It starts nothing.
func NewHub(o HubOptions) *Hub {
	if o.Guard == nil {
		o.Guard = &netguard.Guard{}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	h := &Hub{o: o, client: guardedClient(o.Guard), server: map[string]Sender{}, started: o.Now(),
		wake: make(chan struct{}, 1), busy: map[string]bool{}, seen: map[string]time.Time{}}
	for _, s := range o.Server {
		h.server[serverPrefix+s.Name()] = s
	}
	return h
}

// ServerChannels lists the channels set on the server, by id and type, never
// with an address.
func (h *Hub) ServerChannels() []store.AlertChannel {
	out := make([]store.AlertChannel, len(h.o.Server))
	for i, s := range h.o.Server {
		out[i] = store.AlertChannel{ID: serverPrefix + s.Name(), Name: "Set on the server (" + s.Name() + ")",
			Type: s.Name(), Kinds: ServerKinds, TeamIDs: []string{}, Enabled: true}
	}
	return out
}

// chosen lists the channels that get an event of kind about teamID. A channel
// that lists the team wins over every channel with no team list, even while it
// is paused, so nothing goes elsewhere by accident. Paused channels are left
// out of the result.
func (h *Hub) chosen(ctx context.Context, orgID, teamID, kind string) ([]store.AlertChannel, error) {
	all, err := h.o.Store.ListAlertChannels(ctx)
	if err != nil {
		return nil, fmt.Errorf("list alert channels: %w", err)
	}
	var listed, open []store.AlertChannel
	for _, c := range all {
		switch {
		case c.OrgID != orgID || !slices.Contains(c.Kinds, kind):
		case len(c.TeamIDs) == 0:
			open = append(open, c)
		case teamID != "" && slices.Contains(c.TeamIDs, teamID):
			listed = append(listed, c)
		}
	}
	if len(listed) > 0 {
		open = listed
	} else if slices.Contains(ServerKinds, kind) {
		open = append(open, h.ServerChannels()...)
	}
	return slices.DeleteFunc(open, func(c store.AlertChannel) bool { return !c.Enabled }), nil
}

// Wants implements Publisher.
func (h *Hub) Wants(ctx context.Context, orgID, teamID, kind string) (bool, error) {
	c, err := h.chosen(ctx, orgID, teamID, kind)
	return len(c) > 0, err
}

func (h *Hub) recent(orgID, dedup string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.seen[orgID+" "+dedup]
	return ok && h.o.Now().Sub(t) < seenEvery
}

func (h *Hub) note(orgID, dedup string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen[orgID+" "+dedup] = h.o.Now()
}

func (h *Hub) touch(ctx context.Context, orgID, dedup string) error {
	now := h.o.Now().UTC()
	return h.o.Store.TouchAlertEvent(ctx, orgID, dedup, now, now.Add(-seenEvery))
}

// Seen implements Publisher.
func (h *Hub) Seen(ctx context.Context, orgID, key string) error {
	dedup := key + store.AlertOpenSuffix
	if h.recent(orgID, dedup) {
		return nil
	}
	if err := h.touch(ctx, orgID, dedup); err != nil {
		return err
	}
	h.note(orgID, dedup)
	return nil
}

// Publish implements Publisher. An event that no channel would receive is not
// stored, so a channel added later still gets a problem that lasts.
func (h *Hub) Publish(ctx context.Context, e Event) error {
	dedup, state := e.Key, store.AlertOnce
	if e.Lasting {
		dedup, state = e.Key+store.AlertOpenSuffix, store.AlertOpen
		if h.recent(e.OrgID, dedup) {
			return nil
		}
		if err := h.touch(ctx, e.OrgID, dedup); err != nil {
			return err
		}
	}
	channels, err := h.chosen(ctx, e.OrgID, e.TeamID, e.Kind)
	if err != nil || len(channels) == 0 {
		return err
	}
	data, err := json.Marshal(e.Body)
	if err != nil {
		return fmt.Errorf("alert body: %w", err)
	}
	now := h.o.Now().UTC()
	created, err := h.o.Store.PublishAlertEvent(ctx, store.AlertEvent{OrgID: e.OrgID, TeamID: e.TeamID, Kind: e.Kind,
		Key: e.Key, Dedup: dedup, Title: clean(e.Title), Text: e.Text, Severity: e.Severity, Data: string(data),
		State: state, CreatedAt: now, SeenAt: now}, deliveries(store.AlertFired, now, channels))
	if err != nil {
		return err
	}
	if e.Lasting {
		h.note(e.OrgID, dedup)
	}
	if created {
		h.poke()
	}
	return nil
}

func deliveries(phase string, now time.Time, channels []store.AlertChannel) []store.AlertDelivery {
	out := make([]store.AlertDelivery, len(channels))
	for i, c := range channels {
		out[i] = store.AlertDelivery{Phase: phase, ChannelID: c.ID, ChannelName: c.Name, ChannelType: c.Type,
			CreatedAt: now, NextAt: now}
	}
	return out
}

// Resolve ends the open problem named key now. Producers that only see a
// problem do not need it: an event not seen for a while ends by itself.
func (h *Hub) Resolve(ctx context.Context, orgID, key string) error {
	open, err := h.o.Store.ListOpenAlertEvents(ctx)
	if err != nil {
		return err
	}
	for _, e := range open {
		if e.OrgID == orgID && e.Dedup == key+store.AlertOpenSuffix {
			return h.resolve(ctx, e, h.o.Now().Add(24*time.Hour))
		}
	}
	return nil
}

// resolve ends an event last seen at or before seenBefore. The end is sent to
// the channels that were sent, or are owed, the first message: always
// PagerDuty, the others only for a provider that recovered.
func (h *Hub) resolve(ctx context.Context, e store.AlertEvent, seenBefore time.Time) error {
	sent, err := h.o.Store.ListAlertEventDeliveries(ctx, e.ID)
	if err != nil {
		return err
	}
	now := h.o.Now().UTC()
	var end []store.AlertDelivery
	for _, d := range sent {
		if d.Phase != store.AlertFired || d.Status == store.DeliveryFailed ||
			(d.ChannelType != TypePagerDuty && !slices.Contains(recoveryKinds, e.Kind)) {
			continue
		}
		end = append(end, store.AlertDelivery{Phase: store.AlertEnded, ChannelID: d.ChannelID, ChannelName: d.ChannelName,
			ChannelType: d.ChannelType, CreatedAt: now, NextAt: now})
	}
	done, err := h.o.Store.ResolveAlertEvent(ctx, e.ID, now, seenBefore.UTC(), end)
	if err != nil || !done {
		return err
	}
	h.mu.Lock()
	delete(h.seen, e.OrgID+" "+e.Dedup)
	h.mu.Unlock()
	h.poke()
	return nil
}

func (h *Hub) poke() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// isServer reports whether id names a channel set on the server.
func isServer(id string) bool { return strings.HasPrefix(id, serverPrefix) }

// Test sends one message to a channel now, without retry. The error is a fixed
// phrase that may be shown. A PagerDuty test is resolved at once.
func (h *Hub) Test(ctx context.Context, c store.AlertChannel) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	now := h.o.Now().UTC()
	id := store.NewID(store.PrefixAlertEvent)
	m := outgoing{ID: id, deliveryID: store.NewID(store.PrefixAlertDelivery), Type: "test", Status: statusFired,
		Title: "test message", Text: "Test message from zapway for the channel " + clean(c.Name) + ".",
		Severity: SeverityInfo, OrgID: c.OrgID, CreatedAt: now, Data: json.RawMessage(`{}`)}
	err := h.send(ctx, c, m)
	if err == nil && c.Type == TypePagerDuty {
		m.Status = statusResolved
		err = h.send(ctx, c, m)
	}
	if err != nil {
		return errors.New(reason(err))
	}
	return nil
}
