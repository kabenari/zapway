package admin

// A provider's commitment or credit (WI-86). Headroom routing prefers a
// provider while it has money left. Every money figure is an estimate.

import (
	"context"
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/zapway/zapway/internal/headroom"
	"github.com/zapway/zapway/internal/store"
)

const maxCommitmentUSD = 1e9

type commitmentValues struct {
	Kind          store.CommitmentKind `json:"kind"`
	AmountUSD     float64              `json:"amount_usd"`
	UsedBeforeUSD float64              `json:"used_before_usd"`
	StartsAt      time.Time            `json:"starts_at"`
	EndsAt        time.Time            `json:"ends_at"`
}

type commitmentDTO struct {
	commitmentValues
	UsedUSD   float64  `json:"used_usd"`
	PerDayUSD float64  `json:"per_day_usd"`
	Warnings  []string `json:"warnings"`
}

type commitmentReplyDTO struct {
	Commitment *commitmentDTO `json:"commitment"`
	Note       string         `json:"note"`
}

func (a *api) commitmentReply(ctx context.Context, c store.ProviderCommitment) (commitmentReplyDTO, error) {
	s, err := headroom.ReadStatus(ctx, a.st, c, a.now())
	if err != nil {
		return commitmentReplyDTO{}, mapStoreError(opRead, err)
	}
	usd := func(nano int64) float64 { return float64(nano) / nanoPerUSD }
	return commitmentReplyDTO{Note: headroom.EstimateNote, Commitment: &commitmentDTO{
		commitmentValues: commitmentValues{Kind: c.Kind, AmountUSD: usd(c.AmountNanoUSD), UsedBeforeUSD: usd(c.UsedBeforeNanoUSD),
			StartsAt: c.StartsAt.UTC(), EndsAt: c.EndsAt.UTC()},
		UsedUSD: usd(s.UsedNanoUSD), PerDayUSD: usd(s.PerDayNanoUSD), Warnings: s.Warnings,
	}}, nil
}

func (a *api) getProviderCommitment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := a.orgProvider(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	c, err := a.st.GetProviderCommitment(ctx, p.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, commitmentReplyDTO{Note: headroom.EstimateNote})
		return nil
	}
	if err != nil {
		return mapStoreError(opRead, err)
	}
	out, err := a.commitmentReply(ctx, c)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// toCommitment checks a request body.
func toCommitment(v commitmentValues) (store.ProviderCommitment, error) {
	var c store.ProviderCommitment
	if v.Kind != store.CommitmentPromised && v.Kind != store.CommitmentCredit {
		return c, badRequest("kind must be commitment or credit")
	}
	amount, used := int64(math.Round(v.AmountUSD*nanoPerUSD)), int64(math.Round(v.UsedBeforeUSD*nanoPerUSD))
	if v.AmountUSD > maxCommitmentUSD || amount <= 0 {
		return c, badRequest("amount_usd must be above 0 and at most 1000000000")
	}
	if v.UsedBeforeUSD < 0 || v.UsedBeforeUSD > maxCommitmentUSD {
		return c, badRequest("used_before_usd must be from 0 to 1000000000")
	}
	if v.StartsAt.Year() < 2000 || v.EndsAt.Year() > 2200 || !v.EndsAt.After(v.StartsAt) {
		return c, badRequest("ends_at must be after starts_at")
	}
	return store.ProviderCommitment{Kind: v.Kind, AmountNanoUSD: amount, UsedBeforeNanoUSD: used,
		StartsAt: v.StartsAt.UTC(), EndsAt: v.EndsAt.UTC()}, nil
}

func (a *api) putProviderCommitment(w http.ResponseWriter, r *http.Request) error {
	var req commitmentValues
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	c, err := toCommitment(req)
	if err != nil {
		return err
	}
	ctx := r.Context()
	err = a.st.InTx(ctx, func(tx store.Store) error {
		p, err := a.orgProvider(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		c.ProviderID = p.ID
		if c, err = tx.SetProviderCommitment(ctx, c); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	out, err := a.commitmentReply(ctx, c)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (a *api) deleteProviderCommitment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := a.orgProvider(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteProviderCommitment(ctx, p.ID); err != nil {
		return mapStoreError(opWrite, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
