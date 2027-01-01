package telemetry

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

type guardStore struct {
	RollupWriter
	rows   []store.GuardrailHit
	pruned []time.Time
	err    error
}

func (s *guardStore) AddGuardrailHits(_ context.Context, hits []store.GuardrailHit) error {
	if s.err == nil {
		s.rows = append(s.rows, hits...)
	}
	return s.err
}

func (s *guardStore) DeleteGuardrailHitsBefore(_ context.Context, t time.Time) error {
	s.pruned = append(s.pruned, t)
	return nil
}

// Counts are added up by hour, kept when a write fails and pruned after 90
// days.
func TestGuardrailCountsFlush(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	w := &guardStore{err: errors.New("down")}
	p := New(w, Options{Now: func() time.Time { return now }})
	hit := GuardrailHit{GuardrailID: "grl_a", Direction: "input", Verdict: "blocked"}
	p.CountGuardrail([]GuardrailHit{hit})
	p.CountGuardrail([]GuardrailHit{hit})
	if err := p.flushGuardHits(t.Context(), true); err == nil {
		t.Fatal("want the write error")
	}
	w.err = nil
	p.CountGuardrail([]GuardrailHit{hit})
	if err := p.flushGuardHits(t.Context(), false); err != nil || len(w.rows) != 0 {
		t.Fatalf("wrote before the retry delay: %v %v", w.rows, err)
	}
	now = now.Add(time.Minute)
	if err := p.flushGuardHits(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if len(w.rows) != 1 || w.rows[0].Requests != 3 || !w.rows[0].Hour.Equal(now.Truncate(time.Hour)) {
		t.Fatalf("rows = %+v", w.rows)
	}
	if len(w.pruned) != 1 || !w.pruned[0].Equal(now.Add(-90*24*time.Hour)) {
		t.Fatalf("pruned = %v", w.pruned)
	}
}
