package admin

// How smart configs routed requests (WI-88). A pick holds no request text.

import (
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	defaultPicks = 20
	maxPicks     = 50
)

type routePickDTO struct {
	CreatedAt            time.Time `json:"created_at"`
	TraceID              string    `json:"trace_id"`
	ConfigID             string    `json:"config_id"`
	KeyID                string    `json:"key_id"`
	TeamID               string    `json:"team_id"`
	Reason               string    `json:"reason"`
	Kind                 string    `json:"kind"`
	KindConfidence       float64   `json:"kind_confidence"`
	Difficulty           string    `json:"difficulty"`
	DifficultyConfidence float64   `json:"difficulty_confidence"`
	Target               string    `json:"target"`
	Provider             string    `json:"provider"`
	Model                string    `json:"model"`
	LabelModel           string    `json:"label_model"`
	LabelCostUSD         float64   `json:"label_cost_usd"`
	LabelMillis          int64     `json:"label_ms"`
}

type routePickGroupDTO struct {
	Reason       string  `json:"reason"`
	Target       string  `json:"target"`
	Requests     int64   `json:"requests"`
	LabelCostUSD float64 `json:"label_cost_usd"`
}

type routePickSummaryDTO struct {
	From         time.Time           `json:"from"`
	To           time.Time           `json:"to"`
	Requests     int64               `json:"requests"`
	Groups       []routePickGroupDTO `json:"groups"`
	LabelCostUSD float64             `json:"label_cost_usd"`
	// Asked counts the requests that asked a decision model; the delays are
	// theirs.
	Asked       int64 `json:"asked"`
	MeanLabelMS int64 `json:"mean_label_ms"`
	P95LabelMS  int64 `json:"p95_label_ms"`
	// Dropped picks were not recorded by this process.
	Dropped int64 `json:"dropped"`
}

func (a *api) listRoutePicks(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	limit := defaultPicks
	if v := query.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPicks {
			return badRequest("limit must be 1 to 50")
		}
		limit = n
	}
	list, err := a.st.ListRoutePicks(r.Context(), principalFrom(r.Context()).User.OrgID, query.Get("config_id"), limit)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	out := make([]routePickDTO, 0, len(list))
	for _, p := range list {
		out = append(out, routePickDTO{CreatedAt: p.CreatedAt.UTC(), TraceID: p.TraceID, ConfigID: p.ConfigID, KeyID: p.KeyID,
			TeamID: p.TeamID, Reason: p.Reason, Kind: p.Kind, KindConfidence: p.KindConfidence, Difficulty: p.Difficulty,
			DifficultyConfidence: p.DifficultyConfidence, Target: p.Target, Provider: p.Provider, Model: p.Model,
			LabelModel: p.LabelModel, LabelCostUSD: nanoUSD(p.LabelCostNanoUSD), LabelMillis: p.LabelMillis})
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
	return nil
}

func (a *api) getRoutePickSummary(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	configID := query.Get("config_id")
	if configID == "" {
		return badRequest("config_id is required")
	}
	q, err := parseAnalyticsQuery(url.Values{"from": query["from"], "to": query["to"]}, a.now())
	if err != nil {
		return err
	}
	s, err := a.st.SummarizeRoutePicks(r.Context(), principalFrom(r.Context()).User.OrgID, configID, q.from, q.to)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	out := routePickSummaryDTO{From: q.from, To: q.to, Groups: []routePickGroupDTO{}, Asked: s.Asked,
		MeanLabelMS: s.MeanLabelMillis, P95LabelMS: s.P95LabelMillis}
	var cost int64
	for _, g := range s.Groups {
		out.Requests += g.Count
		cost += g.LabelCostNanoUSD
		out.Groups = append(out.Groups, routePickGroupDTO{Reason: g.Reason, Target: g.Target, Requests: g.Count,
			LabelCostUSD: nanoUSD(g.LabelCostNanoUSD)})
	}
	out.LabelCostUSD = nanoUSD(cost)
	if a.requestTypes != nil {
		out.Dropped = a.requestTypes.PicksDropped()
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
