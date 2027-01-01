package admin

// Provider limits (WI-84): requests and tokens per minute and a dollar budget on
// a provider and on each of its credentials.

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// ProviderUsageReader reads the live usage of a provider limit.
// *policy.Admitter satisfies it.
type ProviderUsageReader interface {
	ProviderUsage(id string, l *snapshot.Limit) policy.ProviderUsage
}

type providerLimitValues struct {
	RPM       int64   `json:"rpm"`
	TPM       int64   `json:"tpm"`
	BudgetUSD float64 `json:"budget_usd"`
	// BudgetPeriod is daily, weekly, monthly or total, and "" without a budget.
	BudgetPeriod store.Period `json:"budget_period"`
}

type providerLimitDTO struct {
	providerLimitValues
	UsedRequests int64      `json:"used_requests"`
	UsedTokens   int64      `json:"used_tokens"`
	SpentUSD     float64    `json:"spent_usd"`
	ResetsAt     *time.Time `json:"resets_at"`
	// Full names the limit that is used up now: "", rpm, tpm or budget.
	Full string `json:"full"`
}

type credentialLimitDTO struct {
	ID      string           `json:"id"`
	Label   string           `json:"label"`
	Enabled bool             `json:"enabled"`
	Limit   providerLimitDTO `json:"limit"`
}

type providerLimitsDTO struct {
	Provider    providerLimitDTO     `json:"provider"`
	Credentials []credentialLimitDTO `json:"credentials"`
}

func (a *api) limitDTO(l store.ProviderLimit) providerLimitDTO {
	out := providerLimitDTO{providerLimitValues: providerLimitValues{RPM: l.RPM, TPM: l.TPM,
		BudgetUSD: float64(l.BudgetNanoUSD) / 1e9, BudgetPeriod: l.Period}}
	if l.ScopeID == "" {
		return out
	}
	u := policy.ProviderUsage{SpentNanoUSD: l.SpentNanoUSD, ResetAt: l.ResetAt}
	if a.providerUsage != nil {
		u = a.providerUsage.ProviderUsage(l.ScopeID, &snapshot.Limit{RPM: l.RPM, TPM: l.TPM, BudgetNanoUSD: l.BudgetNanoUSD,
			Period: l.Period, BudgetEpoch: l.BudgetEpoch, SpentNanoUSD: l.SpentNanoUSD, ResetAt: l.ResetAt})
	}
	out.UsedRequests, out.UsedTokens, out.Full = u.Requests, u.Tokens, u.Full
	if l.BudgetNanoUSD > 0 {
		out.SpentUSD = float64(u.SpentNanoUSD) / 1e9
		if !u.ResetAt.IsZero() {
			t := u.ResetAt.UTC()
			out.ResetsAt = &t
		}
	}
	return out
}

// providerLimitRows reads the limits of one provider, by scope id.
func providerLimitRows(ctx context.Context, st store.Store, providerID string) (map[string]store.ProviderLimit, error) {
	all, err := st.ListProviderLimits(ctx)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	out := map[string]store.ProviderLimit{}
	for _, l := range all {
		if l.ProviderID == providerID {
			out[l.ScopeID] = l
		}
	}
	return out, nil
}

func (a *api) getProviderLimits(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := a.orgProvider(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	rows, err := providerLimitRows(ctx, a.st, p.ID)
	if err != nil {
		return err
	}
	creds, err := a.st.ListCredentials(ctx, p.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	slices.SortStableFunc(creds, func(x, y store.ProviderCredential) int { return cmp.Compare(x.ID, y.ID) })
	out := providerLimitsDTO{Provider: a.limitDTO(rows[p.ID]), Credentials: []credentialLimitDTO{}}
	for _, c := range creds {
		out.Credentials = append(out.Credentials, credentialLimitDTO{ID: c.ID, Label: c.Label, Enabled: c.Enabled, Limit: a.limitDTO(rows[c.ID])})
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// toProviderLimit checks a request body.
func toProviderLimit(v providerLimitValues) (store.ProviderLimit, error) {
	var l store.ProviderLimit
	for _, n := range []int64{v.RPM, v.TPM} {
		if n < 0 || n > policy.MaxRateLimit {
			return l, badRequest("rpm and tpm must be from 0 to " + strconv.Itoa(policy.MaxRateLimit) + "; 0 is no limit")
		}
	}
	if v.BudgetUSD < 0 || v.BudgetUSD > maxProviderBudgetUSD {
		return l, badRequest("budget_usd must be a number from 0 to 1000000000; 0 is no budget")
	}
	l.RPM, l.TPM, l.BudgetNanoUSD = v.RPM, v.TPM, int64(math.Round(v.BudgetUSD*1e9))
	if l.BudgetNanoUSD > 0 {
		if !v.BudgetPeriod.Valid() {
			return l, badRequest("budget_period must be daily, weekly, monthly or total")
		}
		l.Period = v.BudgetPeriod
	}
	return l, nil
}

const maxProviderBudgetUSD = 1e9

func (a *api) putProviderLimits(w http.ResponseWriter, r *http.Request) error {
	return a.putLimits(w, r, false)
}

func (a *api) putCredentialLimits(w http.ResponseWriter, r *http.Request) error {
	return a.putLimits(w, r, true)
}

func (a *api) putLimits(w http.ResponseWriter, r *http.Request, credential bool) error {
	var req providerLimitValues
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	l, err := toProviderLimit(req)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var out store.ProviderLimit
	err = a.st.InTx(ctx, func(tx store.Store) error {
		p, err := a.orgProvider(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		l.ProviderID = p.ID
		if credential {
			c, err := a.orgCredential(r, tx, p.ID)
			if err != nil {
				return err
			}
			l.CredentialID = c.ID
		}
		if out, err = tx.SetProviderLimit(ctx, l); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, a.limitDTO(out))
	return nil
}
