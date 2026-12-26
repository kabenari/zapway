package sqlstore

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

const (
	defaultAuditLimit = 100
	maxAuditLimit     = 1001
)

// AppendAuditEvent implements store.Audit. It emits no change signal.
func (s *Store) AppendAuditEvent(ctx context.Context, e store.AuditEvent) (store.AuditEvent, error) {
	if err := required("audit action", e.Action); err != nil {
		return store.AuditEvent{}, fmt.Errorf("append audit event: %w", err)
	}
	detail, err := jsonText("audit detail", e.Detail)
	if err != nil {
		return store.AuditEvent{}, fmt.Errorf("append audit event: %w", err)
	}
	now := s.now()
	var row sqlcgen.AuditEvent
	err = s.write(ctx, "append audit event", false, func(q *sqlcgen.Queries) (err error) {
		row, err = q.AppendAuditEvent(ctx, sqlcgen.AppendAuditEventParams{
			ID: idOr(e.ID, store.PrefixAudit), Ts: tsOr(e.TS, now), ActorType: e.ActorType, ActorID: e.ActorID,
			Action: e.Action, ResourceType: e.ResourceType, ResourceID: e.ResourceID, Detail: detail, Ip: e.IP, OrgID: e.OrgID,
		})
		return err
	})
	if err != nil {
		return store.AuditEvent{}, err
	}
	return auditFrom(row), nil
}

// ListAuditEvents implements store.Audit. Events are newest first. Since is
// inclusive and Until exclusive. Limit defaults to 100 and is capped at 1001 (a page of 1000 and one to tell of a next).
func (s *Store) ListAuditEvents(ctx context.Context, f store.AuditFilter) ([]store.AuditEvent, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = defaultAuditLimit
	}
	limit = min(limit, maxAuditLimit)
	until := int64(math.MaxInt64)
	if !f.Until.IsZero() {
		until = f.Until.UnixMilli()
	}
	cursorTS := int64(math.MaxInt64)
	if f.BeforeID != "" {
		cursorTS = f.BeforeTS.UnixMilli()
	}
	rows, err := s.r.ListAuditEvents(ctx, sqlcgen.ListAuditEventsParams{
		Since: toMS(f.Since), Until: until, OrgID: f.OrgID, ActorID: f.ActorID, Action: f.Action,
		ResourceType: f.ResourceType, ResourceID: f.ResourceID,
		CursorTs: cursorTS, CursorID: f.BeforeID, MaxRows: int64(limit),
	})
	return many(s.d, "list audit events", rows, err, auditFrom)
}

// DeleteAuditEventsBefore implements store.Audit. It emits no change signal.
func (s *Store) DeleteAuditEventsBefore(ctx context.Context, before time.Time) error {
	return s.write(ctx, "delete old audit events", false, func(q *sqlcgen.Queries) error {
		return q.DeleteAuditEventsBefore(ctx, toMS(before))
	})
}
