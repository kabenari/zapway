package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/store"
)

// The key page (WI-65): one key's limits, spend, activity and requests. Every
// route here loads the key through orgKey, so a member reaches only their own.

type keyBudgetDTO struct {
	// Source is "key" for the key's own budget and "shared" for a pot.
	Source     string     `json:"source"`
	Name       string     `json:"name"`
	ProviderID *string    `json:"provider_id"`
	Period     string     `json:"period"`
	LimitUSD   float64    `json:"limit_usd"`
	SpentUSD   float64    `json:"spent_usd"`
	LeftUSD    float64    `json:"left_usd"`
	ResetAt    *time.Time `json:"reset_at"`
}

type namedRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type keyLimitsDTO struct {
	Policy          *namedRef      `json:"policy"`
	BudgetMode      string         `json:"budget_mode"`
	AllowedModels   []string       `json:"allowed_models"`
	DeniedModels    []string       `json:"denied_models"`
	RPM             *int64         `json:"rpm"`
	TPM             *int64         `json:"tpm"`
	UnlimitedBudget bool           `json:"unlimited_budget"`
	RequestLogging  *bool          `json:"request_logging"`
	Budgets         []keyBudgetDTO `json:"budgets"`
	Config          *namedRef      `json:"config"`
	// Owner is the user's email, or the team or service account name.
	Owner     string     `json:"owner"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// budgetView is one budget row as the key page shows it. Spend stored for a
// window that has reset is not spend of this one.
func (a *api) budgetView(source, name string, providerID *string, b store.Budget) keyBudgetDTO {
	d := toBudgetDTO(b)
	if d.ResetAt != nil && !d.ResetAt.After(a.now()) {
		d.SpentUSD, d.ResetAt = 0, nil
	}
	return keyBudgetDTO{Source: source, Name: name, ProviderID: providerID, Period: d.Period, LimitUSD: d.LimitUSD,
		SpentUSD: d.SpentUSD, LeftUSD: max(d.LimitUSD-d.SpentUSD, 0), ResetAt: d.ResetAt}
}

func (a *api) getKeyLimits(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	raw, err := keyPolicyBody(ctx, a.st, k.ID)
	if err != nil {
		return err
	}
	body, err := policy.Parse(raw)
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	out := keyLimitsDTO{AllowedModels: orEmpty(body.Allow), DeniedModels: orEmpty(body.Deny),
		UnlimitedBudget: unlimited(body), RequestLogging: body.Tracing, Budgets: []keyBudgetDTO{}}
	if body.RateLimits != nil {
		out.RPM, out.TPM = body.RateLimits.RPM, body.RateLimits.TPM
	}
	if !k.ExpiresAt.IsZero() {
		t := k.ExpiresAt.UTC()
		out.ExpiresAt = &t
	}
	if k.PolicyID != nil {
		p, err := orgLimitPolicy(ctx, a.st, *k.PolicyID)
		if err != nil {
			return err
		}
		out.Policy, out.BudgetMode = &namedRef{ID: p.ID, Name: p.Name}, string(p.BudgetMode)
	}
	own, err := keyBudgets(ctx, a.st, k.ID)
	if err != nil {
		return err
	}
	for _, b := range own {
		out.Budgets = append(out.Budgets, a.budgetView("key", "", nil, b))
	}
	shared, err := sharedByKey(ctx, a.st, k.OrgID)
	if err != nil {
		return err
	}
	for _, id := range shared[k.ID].ids {
		sb, err := a.st.GetSharedBudget(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return mapStoreError(opRead, err)
		}
		rows, err := scopeBudgets(ctx, a.st, store.ScopeShared, id)
		if err != nil {
			return err
		}
		for _, b := range rows {
			out.Budgets = append(out.Budgets, a.budgetView("shared", sb.Name, sb.ProviderID, b))
		}
	}
	if k.ConfigID != nil {
		c, err := a.st.GetConfig(ctx, *k.ConfigID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return mapStoreError(opRead, err)
		}
		out.Config = &namedRef{ID: *k.ConfigID, Name: c.Name}
	}
	if out.Owner, err = a.ownerName(ctx, k); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (a *api) ownerName(ctx context.Context, k store.VirtualKey) (string, error) {
	var (
		name string
		err  error
	)
	switch {
	case k.ServiceAccountID != nil:
		var s store.ServiceAccount
		s, err = a.st.GetServiceAccount(ctx, *k.ServiceAccountID)
		name = s.Name
	case k.UserID != nil:
		var u store.User
		u, err = a.st.GetUser(ctx, *k.UserID)
		name = u.Email
	case k.TeamID != nil:
		var t store.Team
		t, err = a.st.GetTeam(ctx, *k.TeamID)
		name = t.Name
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", mapStoreError(opRead, err)
	}
	return name, nil
}

// getKeyUsage is the usage report of one key, with the filters and grouping of
// the organisation report.
func (a *api) getKeyUsage(w http.ResponseWriter, r *http.Request) error {
	k, err := a.orgKey(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	q, err := parseAnalyticsQuery(r.URL.Query(), a.now())
	if err != nil {
		return err
	}
	q.onlyKey = k.ID
	return a.writeUsage(w, r, q)
}

const (
	recentPerView  = 100
	recentOrgScan  = 2000
	recentMaxLimit = 500
)

type recentRequestDTO struct {
	Time         time.Time         `json:"time"`
	TraceID      string            `json:"trace_id"`
	KeyID        string            `json:"key_id"`
	Provider     string            `json:"provider"`
	Model        string            `json:"model"`
	Status       int               `json:"status"`
	Outcome      string            `json:"outcome"`
	ErrorKind    string            `json:"error_kind"`
	Stream       bool              `json:"stream"`
	InputTokens  int64             `json:"input_tokens"`
	OutputTokens int64             `json:"output_tokens"`
	CachedTokens int64             `json:"cached_tokens"`
	CostNanoUSD  int64             `json:"cost_nanousd"`
	LatencyMs    int64             `json:"latency_ms"`
	Tags         map[string]string `json:"tags"`
}

// writeRecent lists the newest requests that pass the analytics filters of the
// query. It holds metadata only: the store has no column for content.
func (a *api) writeRecent(w http.ResponseWriter, r *http.Request, keyID string, scan int) error {
	query := r.URL.Query()
	limit := recentPerView
	if v := query.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > recentMaxLimit {
			return badRequest("limit must be an integer from 1 to 500")
		}
		limit = n
	}
	query.Del("limit")
	q, err := parseAnalyticsQuery(query, a.now())
	if err != nil {
		return err
	}
	ctx := r.Context()
	rows, err := a.st.ListRecentRequests(ctx, principalFrom(ctx).User.OrgID, keyID, scan)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	bounded := query.Get("from") != "" || query.Get("to") != ""
	rows = slices.DeleteFunc(rows, func(x store.RecentRequest) bool {
		if bounded && (x.TS.Before(q.from) || !x.TS.Before(q.to)) {
			return true
		}
		as := store.UsageRollup{KeyID: x.KeyID, UserID: x.UserID, TeamID: x.TeamID, Provider: x.Provider,
			Model: x.Model, Status: x.Status}
		if !q.matches(as) {
			return true
		}
		if k, v, ok := strings.Cut(q.tagFilter, "="); ok && x.Tags[k] != v {
			return true
		}
		return false
	})
	out := []recentRequestDTO{}
	for _, x := range rows[:min(limit, len(rows))] {
		tags := x.Tags
		if tags == nil {
			tags = map[string]string{}
		}
		out = append(out, recentRequestDTO{Time: x.TS.UTC(), TraceID: x.TraceID, KeyID: x.KeyID, Provider: x.Provider,
			Model: x.Model, Status: x.Status, Outcome: x.Outcome, ErrorKind: x.ErrorKind, Stream: x.Stream,
			InputTokens: x.InputTokens, OutputTokens: x.OutputTokens, CachedTokens: x.CachedTokens,
			CostNanoUSD: x.CostNanoUSD, LatencyMs: x.LatencyMs, Tags: tags})
	}
	writeJSON(w, http.StatusOK, struct {
		Data []recentRequestDTO `json:"data"`
	}{out})
	return nil
}

func (a *api) listKeyRequests(w http.ResponseWriter, r *http.Request) error {
	k, err := a.orgKey(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.writeRecent(w, r, k.ID, recentMaxLimit)
}

func (a *api) listRecentRequests(w http.ResponseWriter, r *http.Request) error {
	return a.writeRecent(w, r, "", recentOrgScan)
}
