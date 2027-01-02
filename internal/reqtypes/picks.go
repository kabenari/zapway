package reqtypes

// The picks of smart routing (WI-88) are written here, off the request path,
// and pruned with the labels.

import (
	"context"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/store"
)

// pickQueueSize is how many picks wait to be written.
const pickQueueSize = 1024

// OfferPick implements dataplane.PickSink. It never blocks: with the queue full
// the pick is dropped and counted.
func (w *Worker) OfferPick(p dataplane.Pick) bool {
	select {
	case w.picks <- p:
		return true
	default:
		w.picksDropped.Add(1)
		return false
	}
}

// PicksDropped is how many picks this process did not record.
func (w *Worker) PicksDropped() int64 { return w.picksDropped.Load() }

// writePicks records picks until ctx ends, then what still waits.
func (w *Worker) writePicks(ctx context.Context) {
	for {
		select {
		case p := <-w.picks:
			w.writePick(context.WithoutCancel(ctx), p)
		case <-ctx.Done():
			flush, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeWait)
			defer cancel()
			for flush.Err() == nil {
				select {
				case p := <-w.picks:
					w.writePick(flush, p)
				default:
					return
				}
			}
			return
		}
	}
}

func (w *Worker) writePick(ctx context.Context, p dataplane.Pick) {
	ctx, cancel := context.WithTimeout(ctx, writeWait)
	defer cancel()
	err := w.st.AddRoutePick(ctx, store.RoutePick{OrgID: p.OrgID, CreatedAt: p.Time, TraceID: p.TraceID, ConfigID: p.ConfigID,
		KeyID: p.KeyID, TeamID: p.TeamID, Reason: p.Reason, Kind: p.Kind, KindConfidence: p.KindConfidence,
		Difficulty: p.Difficulty, DifficultyConfidence: p.DifficultyConfidence, Target: p.Target, Provider: p.Provider,
		Model: p.Model, LabelModel: p.LabelModel, LabelCostNanoUSD: p.LabelCostNanoUSD, LabelMillis: p.LabelMillis})
	if err != nil {
		w.picksDropped.Add(1)
		w.log.Warn("route pick not stored", "key_id", p.KeyID, "error", err)
	}
}
