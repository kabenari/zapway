package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

const maxAlertHistory = 1001

func listText(s []string) string {
	if len(s) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(s) // a list of strings always marshals
	return string(b)
}

func textList(s string) []string {
	out := []string{}
	_ = json.Unmarshal([]byte(s), &out) // written by listText
	return out
}

func alertChannelFrom(r sqlcgen.AlertChannel) store.AlertChannel {
	return store.AlertChannel{ID: r.ID, OrgID: r.OrgID, Name: r.Name, Type: r.Type, Config: r.Config, Secret: r.Secret,
		Kinds: textList(r.Kinds), TeamIDs: textList(r.TeamIds), Enabled: r.Enabled,
		CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt)}
}

func alertEventFrom(r sqlcgen.AlertEvent) store.AlertEvent {
	return store.AlertEvent{ID: r.ID, OrgID: r.OrgID, TeamID: r.TeamID, Kind: r.Kind, Key: r.EventKey, Dedup: r.Dedup,
		Title: r.Title, Text: r.Text, Severity: r.Severity, Data: r.Data, State: r.State,
		CreatedAt: fromMS(r.CreatedAt), SeenAt: fromMS(r.SeenAt), ResolvedAt: fromMS(r.ResolvedAt)}
}

func alertDeliveryFrom(r sqlcgen.AlertDelivery) store.AlertDelivery {
	return store.AlertDelivery{ID: r.ID, EventID: r.EventID, Phase: r.Phase, ChannelID: r.ChannelID,
		ChannelName: r.ChannelName, ChannelType: r.ChannelType, Status: r.Status, Attempts: int(r.Attempts),
		NextAt: fromMS(r.NextAt), LeaseUntil: fromMS(r.LeaseUntil), Error: r.Error,
		CreatedAt: fromMS(r.CreatedAt), SentAt: fromMS(r.SentAt)}
}

// CreateAlertChannel implements store.Alerts.
func (s *Store) CreateAlertChannel(ctx context.Context, c store.AlertChannel) (store.AlertChannel, error) {
	for field, v := range map[string]string{"org_id": c.OrgID, "name": c.Name, "type": c.Type, "config": c.Config} {
		if err := required(field, v); err != nil {
			return store.AlertChannel{}, fmt.Errorf("create alert channel: %w", err)
		}
	}
	now := s.now()
	var row sqlcgen.AlertChannel
	err := s.write(ctx, "create alert channel", false, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateAlertChannel(ctx, sqlcgen.CreateAlertChannelParams{ID: idOr(c.ID, store.PrefixAlertChannel),
			OrgID: c.OrgID, Name: c.Name, Type: c.Type, Config: c.Config, Secret: c.Secret, Kinds: listText(c.Kinds),
			TeamIds: listText(c.TeamIDs), Enabled: c.Enabled, CreatedAt: tsOr(c.CreatedAt, now), UpdatedAt: tsOr(c.UpdatedAt, now)})
		return err
	})
	if err != nil {
		return store.AlertChannel{}, err
	}
	return alertChannelFrom(row), nil
}

// GetAlertChannel implements store.Alerts.
func (s *Store) GetAlertChannel(ctx context.Context, id string) (store.AlertChannel, error) {
	row, err := s.r.GetAlertChannel(ctx, id)
	return one(s.d, "get alert channel", row, err, alertChannelFrom)
}

// ListAlertChannels implements store.Alerts.
func (s *Store) ListAlertChannels(ctx context.Context) ([]store.AlertChannel, error) {
	rows, err := s.r.ListAlertChannels(ctx)
	return many(s.d, "list alert channels", rows, err, alertChannelFrom)
}

// UpdateAlertChannel implements store.Alerts.
func (s *Store) UpdateAlertChannel(ctx context.Context, c store.AlertChannel) (store.AlertChannel, error) {
	if err := required("name", c.Name); err != nil {
		return store.AlertChannel{}, fmt.Errorf("update alert channel: %w", err)
	}
	var row sqlcgen.AlertChannel
	err := s.write(ctx, "update alert channel", false, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateAlertChannel(ctx, sqlcgen.UpdateAlertChannelParams{Name: c.Name, Config: c.Config, Secret: c.Secret,
			Kinds: listText(c.Kinds), TeamIds: listText(c.TeamIDs), Enabled: c.Enabled, UpdatedAt: s.now().UnixMilli(), ID: c.ID})
		return err
	})
	if err != nil {
		return store.AlertChannel{}, err
	}
	return alertChannelFrom(row), nil
}

// DeleteAlertChannel implements store.Alerts.
func (s *Store) DeleteAlertChannel(ctx context.Context, id string) error {
	var n int64
	err := s.write(ctx, "delete alert channel", false, func(q *sqlcgen.Queries) (err error) {
		n, err = q.DeleteAlertChannel(ctx, id)
		return err
	})
	if err == nil && n == 0 {
		return fmt.Errorf("delete alert channel: %w", store.ErrNotFound)
	}
	return err
}

func insertDeliveries(ctx context.Context, q *sqlcgen.Queries, eventID string, now time.Time, d []store.AlertDelivery) error {
	for _, x := range d {
		if _, err := q.InsertAlertDelivery(ctx, sqlcgen.InsertAlertDeliveryParams{ID: idOr(x.ID, store.PrefixAlertDelivery),
			EventID: eventID, Phase: x.Phase, ChannelID: x.ChannelID, ChannelName: cleanText(x.ChannelName),
			ChannelType: x.ChannelType, Status: store.DeliveryPending, NextAt: tsOr(x.NextAt, now),
			CreatedAt: tsOr(x.CreatedAt, now)}); err != nil {
			return err
		}
	}
	return nil
}

// PublishAlertEvent implements store.Alerts.
func (s *Store) PublishAlertEvent(ctx context.Context, e store.AlertEvent, d []store.AlertDelivery) (bool, error) {
	for field, v := range map[string]string{"org_id": e.OrgID, "kind": e.Kind, "dedup": e.Dedup} {
		if err := required(field, v); err != nil {
			return false, fmt.Errorf("publish alert event: %w", err)
		}
	}
	now := s.now()
	id := idOr(e.ID, store.PrefixAlertEvent)
	var created bool
	err := s.write(ctx, "publish alert event", false, func(q *sqlcgen.Queries) error {
		n, err := q.InsertAlertEvent(ctx, sqlcgen.InsertAlertEventParams{ID: id, OrgID: e.OrgID, TeamID: e.TeamID, Kind: e.Kind,
			EventKey: cleanText(e.Key), Dedup: cleanText(e.Dedup), Title: cleanText(e.Title), Text: cleanText(e.Text),
			Severity: e.Severity, Data: cleanText(e.Data), State: e.State, CreatedAt: tsOr(e.CreatedAt, now), SeenAt: tsOr(e.SeenAt, now)})
		if created = err == nil && n == 1; !created {
			return err
		}
		return insertDeliveries(ctx, q, id, now, d)
	})
	return created && err == nil, err
}

// GetAlertEvent implements store.Alerts.
func (s *Store) GetAlertEvent(ctx context.Context, id string) (store.AlertEvent, error) {
	row, err := s.r.GetAlertEvent(ctx, id)
	return one(s.d, "get alert event", row, err, alertEventFrom)
}

// TouchAlertEvent implements store.Alerts.
func (s *Store) TouchAlertEvent(ctx context.Context, orgID, dedup string, seen, before time.Time) error {
	return s.write(ctx, "touch alert event", false, func(q *sqlcgen.Queries) error {
		return q.TouchAlertEvent(ctx, sqlcgen.TouchAlertEventParams{Seen: seen.UnixMilli(), OrgID: orgID,
			Dedup: cleanText(dedup), Before: before.UnixMilli()})
	})
}

// ListOpenAlertEvents implements store.Alerts.
func (s *Store) ListOpenAlertEvents(ctx context.Context) ([]store.AlertEvent, error) {
	rows, err := s.r.ListOpenAlertEvents(ctx)
	return many(s.d, "list open alert events", rows, err, alertEventFrom)
}

// ResolveAlertEvent implements store.Alerts.
func (s *Store) ResolveAlertEvent(ctx context.Context, id string, at, seenBefore time.Time, d []store.AlertDelivery) (bool, error) {
	var done bool
	err := s.write(ctx, "resolve alert event", false, func(q *sqlcgen.Queries) error {
		n, err := q.ResolveAlertEvent(ctx, sqlcgen.ResolveAlertEventParams{At: at.UnixMilli(), ID: id, SeenBefore: seenBefore.UnixMilli()})
		if done = err == nil && n == 1; !done {
			return err
		}
		return insertDeliveries(ctx, q, id, s.now(), d)
	})
	return done && err == nil, err
}

// ListAlertEventDeliveries implements store.Alerts.
func (s *Store) ListAlertEventDeliveries(ctx context.Context, eventID string) ([]store.AlertDelivery, error) {
	rows, err := s.r.ListAlertEventDeliveries(ctx, eventID)
	return many(s.d, "list alert deliveries", rows, err, alertDeliveryFrom)
}

// DueAlertChannels implements store.Alerts.
func (s *Store) DueAlertChannels(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.r.DueAlertChannels(ctx, now.UnixMilli())
	if err != nil {
		return nil, s.d.mapErr("list due alert channels", err)
	}
	return rows, nil
}

// DueAlertDeliveries implements store.Alerts.
func (s *Store) DueAlertDeliveries(ctx context.Context, channelID string, now time.Time, limit int) ([]store.AlertDelivery, error) {
	rows, err := s.r.DueAlertDeliveries(ctx, sqlcgen.DueAlertDeliveriesParams{ChannelID: channelID, Now: now.UnixMilli(), MaxRows: int64(limit)})
	return many(s.d, "list due alert deliveries", rows, err, alertDeliveryFrom)
}

// ClaimAlertDelivery implements store.Alerts.
func (s *Store) ClaimAlertDelivery(ctx context.Context, id string, now, until time.Time) (bool, error) {
	var n int64
	err := s.write(ctx, "claim alert delivery", false, func(q *sqlcgen.Queries) (err error) {
		n, err = q.ClaimAlertDelivery(ctx, sqlcgen.ClaimAlertDeliveryParams{Until: until.UnixMilli(), ID: id, Now: now.UnixMilli()})
		return err
	})
	return err == nil && n == 1, err
}

// FinishAlertDelivery implements store.Alerts.
func (s *Store) FinishAlertDelivery(ctx context.Context, d store.AlertDelivery) error {
	return s.write(ctx, "finish alert delivery", false, func(q *sqlcgen.Queries) error {
		return q.FinishAlertDelivery(ctx, sqlcgen.FinishAlertDeliveryParams{Status: d.Status, Attempts: int64(d.Attempts),
			NextAt: toMS(d.NextAt), Error: cleanText(d.Error), SentAt: toMS(d.SentAt), ID: d.ID})
	})
}

// DeleteAlertDelivery implements store.Alerts.
func (s *Store) DeleteAlertDelivery(ctx context.Context, id string) error {
	return s.write(ctx, "delete alert delivery", false, func(q *sqlcgen.Queries) error {
		return q.DeleteAlertDelivery(ctx, id)
	})
}

// ListAlertHistory implements store.Alerts. Limit defaults to 100 and is capped
// at 1001.
func (s *Store) ListAlertHistory(ctx context.Context, f store.AlertFilter) ([]store.AlertRecord, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = defaultAuditLimit
	}
	cursor := int64(math.MaxInt64)
	if f.BeforeID != "" {
		cursor = f.BeforeTime.UnixMilli()
	}
	rows, err := s.r.ListAlertHistory(ctx, sqlcgen.ListAlertHistoryParams{OrgID: f.OrgID, Status: f.Status,
		ChannelID: f.ChannelID, Kind: f.Kind, CursorTs: cursor, CursorID: f.BeforeID, MaxRows: int64(min(limit, maxAlertHistory))})
	return many(s.d, "list alert history", rows, err, func(r sqlcgen.ListAlertHistoryRow) store.AlertRecord {
		return store.AlertRecord{Kind: r.Kind, Title: r.Title, AlertDelivery: alertDeliveryFrom(sqlcgen.AlertDelivery{
			ID: r.ID, EventID: r.EventID, Phase: r.Phase, ChannelID: r.ChannelID, ChannelName: r.ChannelName,
			ChannelType: r.ChannelType, Status: r.Status, Attempts: r.Attempts, NextAt: r.NextAt,
			LeaseUntil: r.LeaseUntil, Error: r.Error, CreatedAt: r.CreatedAt, SentAt: r.SentAt})}
	})
}

// PruneAlerts implements store.Alerts.
func (s *Store) PruneAlerts(ctx context.Context, before time.Time) error {
	return s.write(ctx, "prune alerts", false, func(q *sqlcgen.Queries) error {
		if err := q.PruneAlertDeliveries(ctx, before.UnixMilli()); err != nil {
			return err
		}
		return q.PruneAlertEvents(ctx, before.UnixMilli())
	})
}
