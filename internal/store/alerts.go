package store

import (
	"context"
	"time"
)

// Prefixes of alert ids.
const (
	PrefixAlertChannel  = "alch"
	PrefixAlertEvent    = "alev"
	PrefixAlertDelivery = "aldl"
)

// AlertChannel is one place alerts are sent to, as an admin set it up (WI-85).
// Config is a JSON object with nothing secret; Secret is a sealed JSON map.
type AlertChannel struct {
	ID, OrgID, Name, Type string
	Config                string
	Secret                string
	Kinds, TeamIDs        []string
	Enabled               bool
	CreatedAt, UpdatedAt  time.Time
}

// Alert event states.
const (
	AlertOnce     = "once"
	AlertOpen     = "open"
	AlertResolved = "resolved"
)

// AlertEvent is one thing worth telling. Dedup is unique in the org: a one-off
// event keeps it for ever, an open lasting one until it is resolved.
type AlertEvent struct {
	ID, OrgID, TeamID, Kind, Key, Dedup string
	Title, Text, Severity, Data, State  string
	CreatedAt, SeenAt, ResolvedAt       time.Time
}

// Alert delivery phases and states.
const (
	AlertFired      = "fired"
	AlertEnded      = "resolved"
	DeliveryPending = "pending"
	DeliverySent    = "sent"
	DeliveryFailed  = "failed"
	AlertOpenSuffix = ":open" // ends the Dedup of an open event
)

// AlertDelivery is one message to one channel.
type AlertDelivery struct {
	ID, EventID, Phase                  string
	ChannelID, ChannelName, ChannelType string
	Status                              string
	Attempts                            int
	NextAt, LeaseUntil                  time.Time
	Error                               string
	CreatedAt, SentAt                   time.Time
}

// AlertRecord is a delivery with what it is about.
type AlertRecord struct {
	AlertDelivery
	Kind, Title string
}

// AlertFilter selects history, newest first. Empty fields match all; the
// cursor is the last row of the page before.
type AlertFilter struct {
	OrgID, Status, ChannelID, Kind string
	BeforeTime                     time.Time
	BeforeID                       string
	Limit                          int
}

// Alerts keeps the alert channels and the outbox. Writes emit no change signal.
// Intended for async callers and the admin API.
type Alerts interface {
	CreateAlertChannel(ctx context.Context, c AlertChannel) (AlertChannel, error)
	GetAlertChannel(ctx context.Context, id string) (AlertChannel, error)
	// ListAlertChannels lists every org's channels, oldest first.
	ListAlertChannels(ctx context.Context) ([]AlertChannel, error)
	UpdateAlertChannel(ctx context.Context, c AlertChannel) (AlertChannel, error)
	DeleteAlertChannel(ctx context.Context, id string) error

	// PublishAlertEvent stores the event and its deliveries in one transaction
	// and reports true, or false and writes nothing when the org already has an
	// event with that Dedup.
	PublishAlertEvent(ctx context.Context, e AlertEvent, d []AlertDelivery) (bool, error)
	GetAlertEvent(ctx context.Context, id string) (AlertEvent, error)
	// TouchAlertEvent moves SeenAt of an open event to seen if it is not after
	// before.
	TouchAlertEvent(ctx context.Context, orgID, dedup string, seen, before time.Time) error
	// ListOpenAlertEvents lists every open event.
	ListOpenAlertEvents(ctx context.Context) ([]AlertEvent, error)
	// ResolveAlertEvent ends an open event last seen at or before seenBefore and
	// stores the deliveries in one transaction. It reports false, and writes
	// nothing, when the event is no longer open or was seen since.
	ResolveAlertEvent(ctx context.Context, id string, at, seenBefore time.Time, d []AlertDelivery) (bool, error)
	ListAlertEventDeliveries(ctx context.Context, eventID string) ([]AlertDelivery, error)

	// DueAlertChannels lists the channels with a delivery that may be claimed.
	DueAlertChannels(ctx context.Context, now time.Time) ([]string, error)
	// DueAlertDeliveries lists a channel's claimable deliveries, oldest first.
	// A resolved message waits while its fired message is still pending.
	DueAlertDeliveries(ctx context.Context, channelID string, now time.Time, limit int) ([]AlertDelivery, error)
	// ClaimAlertDelivery leases a due delivery until until and reports true, or
	// false when it is not due or someone else holds it.
	ClaimAlertDelivery(ctx context.Context, id string, now, until time.Time) (bool, error)
	// FinishAlertDelivery records the result of a claimed delivery and drops its
	// lease.
	FinishAlertDelivery(ctx context.Context, d AlertDelivery) error
	DeleteAlertDelivery(ctx context.Context, id string) error

	ListAlertHistory(ctx context.Context, f AlertFilter) ([]AlertRecord, error)
	// PruneAlerts removes events that ended before before, with their
	// deliveries. An open event is never removed.
	PruneAlerts(ctx context.Context, before time.Time) error
}
