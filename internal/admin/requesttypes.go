package admin

// Request types (WI-87): settings, the decision models to choose from, what the
// labels add up to, and the two paid checks. Text sent to try or accuracy is
// stored, logged and audited nowhere.

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/reqtypes"
	"github.com/zapway/zapway/internal/reqtypes/ask"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	maxRequestTypeKeys = 500
	maxTryText         = 20000
	// A label call is estimated at these tokens before it is made.
	estimateInputTokens, estimateOutputTokens = 1200, 50
	estimateWindow                            = 7 * 24 * time.Hour
	labelPage                                 = 1000
)

type requestTypesDTO struct {
	Configured  bool                 `json:"configured"`
	Enabled     bool                 `json:"enabled"`
	Model       string               `json:"model"`
	Backup      string               `json:"backup"`
	PayKeyID    string               `json:"pay_key_id"`
	Share       int                  `json:"share"`
	KeyIDs      []string             `json:"key_ids"`
	PolicyIDs   []string             `json:"policy_ids"`
	DailyCapUSD float64              `json:"daily_cap_usd"`
	Answers     store.RequestAnswers `json:"answers"`
	Compare     map[string]string    `json:"compare"`
	// Receivers are the providers that get request text.
	Receivers []string   `json:"receivers"`
	UpdatedAt *time.Time `json:"updated_at"`
}

type requestTypesInput struct {
	Enabled     bool                  `json:"enabled"`
	Model       string                `json:"model"`
	Backup      string                `json:"backup"`
	PayKeyID    string                `json:"pay_key_id"`
	Share       int                   `json:"share"`
	KeyIDs      []string              `json:"key_ids"`
	PolicyIDs   []string              `json:"policy_ids"`
	DailyCapUSD *float64              `json:"daily_cap_usd"`
	Answers     *store.RequestAnswers `json:"answers"`
	Compare     map[string]string     `json:"compare"`
	// ConfirmReceiver names the receivers when switching on.
	ConfirmReceiver []string `json:"confirm_receiver"`
}

type requestTypeModelDTO struct {
	Model            string  `json:"model"`
	Provider         string  `json:"provider"`
	ProviderName     string  `json:"provider_name"`
	InputUSDPerMTok  float64 `json:"input_usd_per_mtok"`
	OutputUSDPerMTok float64 `json:"output_usd_per_mtok"`
}

type requestTypeModelListDTO struct {
	Data []requestTypeModelDTO `json:"data"`
}

type requestTypeEstimateDTO struct {
	Requests7d int64    `json:"requests_7d"`
	DailyUSD   *float64 `json:"daily_usd"` // null with no requests or no price
}

type requestTypeGroupDTO struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Labelled   int            `json:"labelled"`
	Difficulty map[string]int `json:"difficulty"`
	Kinds      map[string]int `json:"kinds"`
}

type requestTypeServedDTO struct {
	Model    string `json:"model"`
	Labelled int    `json:"labelled"`
}

type requestTypeSavingDTO struct {
	SavedUSD      float64 `json:"saved_usd"`
	Counted       int     `json:"counted"`
	MinConfidence float64 `json:"min_confidence"`
}

type requestTypeSummaryDTO struct {
	From                 time.Time              `json:"from"`
	To                   time.Time              `json:"to"`
	Group                string                 `json:"group"`
	Labelled             int                    `json:"labelled"`
	Private              int                    `json:"private"`
	Failed               int                    `json:"failed"`
	Groups               []requestTypeGroupDTO  `json:"groups"`
	Models               []requestTypeServedDTO `json:"models"`
	DifficultyConfidence float64                `json:"difficulty_confidence"`
	KindConfidence       float64                `json:"kind_confidence"`
	LabelCostUSD         float64                `json:"label_cost_usd"`
	LabelMS              int64                  `json:"label_ms"`
	Dropped              int64                  `json:"dropped"` // by this process since it started
	Capped               int64                  `json:"capped"`  // the same
	Estimate             *requestTypeSavingDTO  `json:"estimate"`
}

type requestTypeTryDTO struct {
	Private              bool    `json:"private"`
	Difficulty           string  `json:"difficulty"`
	DifficultyConfidence float64 `json:"difficulty_confidence"`
	Kind                 string  `json:"kind"`
	KindConfidence       float64 `json:"kind_confidence"`
	Model                string  `json:"model"`
	CompareModel         string  `json:"compare_model"`
	CostUSD              float64 `json:"cost_usd"`
	MS                   int64   `json:"ms"`
}

type requestTypeScoreDTO struct {
	Value string `json:"value"`
	Right int    `json:"right"`
	Total int    `json:"total"`
}

type requestTypeAccuracyDTO struct {
	Builtin      bool                  `json:"builtin"`
	Rows         int                   `json:"rows"`
	Run          int                   `json:"run"`
	Unanswered   int                   `json:"unanswered"`
	Private      int                   `json:"private_skipped"`
	Difficulty   []requestTypeScoreDTO `json:"difficulty"`
	Kinds        []requestTypeScoreDTO `json:"kinds"`
	CostUSD      float64               `json:"cost_usd"`
	StoppedEarly bool                  `json:"stopped_early"`
	Capped       bool                  `json:"capped"`
}

var errRequestTypesOff = apiError{Status: http.StatusServiceUnavailable, Code: codeUnavailable, Message: "request types are not available on this server"}

// savedRequestTypes returns the org's row; ok is false when there is none.
func (a *api) savedRequestTypes(ctx context.Context) (s store.RequestTypeSettings, ok bool, err error) {
	s, err = a.st.GetRequestTypeSettings(ctx, principalFrom(ctx).User.OrgID)
	if errors.Is(err, store.ErrNotFound) {
		return s, false, nil
	}
	if err != nil {
		return s, false, mapStoreError(opRead, err)
	}
	return s, true, nil
}

// receivers are the providers of the decision models, sorted.
func receivers(model, backup string) []string {
	out := []string{}
	for _, m := range []string{model, backup} {
		if slug, _, ok := strings.Cut(m, "/"); ok && !slices.Contains(out, slug) {
			out = append(out, slug)
		}
	}
	slices.Sort(out)
	return out
}

func requestTypesView(s store.RequestTypeSettings, configured bool) requestTypesDTO {
	if !configured {
		s = store.RequestTypeSettings{Share: 10, DailyCapNanoUSD: nanoPerUSD, Answers: ask.DefaultAnswers()}
	}
	out := requestTypesDTO{Configured: configured, Enabled: s.Enabled, Model: s.Model, Backup: s.Backup, PayKeyID: s.PayKeyID,
		Share: s.Share, KeyIDs: append([]string{}, s.KeyIDs...), PolicyIDs: append([]string{}, s.PolicyIDs...),
		DailyCapUSD: nanoUSD(s.DailyCapNanoUSD), Answers: s.Answers, Compare: map[string]string{},
		Receivers: receivers(s.Model, s.Backup)}
	maps.Copy(out.Compare, s.Compare)
	if configured {
		at := s.UpdatedAt.UTC()
		out.UpdatedAt = &at
	}
	return out
}

func (a *api) getRequestTypes(w http.ResponseWriter, r *http.Request) error {
	s, ok, err := a.savedRequestTypes(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, requestTypesView(s, ok))
	return nil
}

// namedModel finds the enabled provider and model a "provider/model" name means.
func (a *api) namedModel(ctx context.Context, name string) (store.Provider, store.Model, error) {
	slug, model, _ := strings.Cut(name, "/")
	unknown := badRequest("choose a model that is set up and enabled, as provider/model")
	p, err := a.st.GetProviderBySlug(ctx, principalFrom(ctx).User.OrgID, slug)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !p.Enabled) {
		return p, store.Model{}, unknown
	}
	if err != nil {
		return p, store.Model{}, mapStoreError(opRead, err)
	}
	models, err := a.st.ListModels(ctx, p.ID)
	if err != nil {
		return p, store.Model{}, mapStoreError(opRead, err)
	}
	for _, m := range models {
		if m.Name == model && m.Enabled {
			return p, m, nil
		}
	}
	return p, store.Model{}, unknown
}

// modelRates is the price of one model; ok is false when it has none.
func (a *api) modelRates(p store.Provider, m store.Model) (pricing.Rates, bool) {
	override, err := pricing.ParseModelOverride(m.PricingOverride)
	if len(m.PricingOverride) == 0 || err != nil {
		override = pricing.Rates{}
	}
	rates, ok := a.pricing.Resolve(p.Type, m.UpstreamID, override)
	return rates, ok && rates.Priced()
}

func (a *api) decides(providerType string) bool {
	m, ok := a.reg.Manifest(providerType)
	return ok && slices.Contains(m.Capabilities, provider.CapDecisions)
}

// checkDecisionModel refuses a model that cannot label, or that the pay key
// cannot use.
func (a *api) checkDecisionModel(ctx context.Context, payKey, name string) error {
	p, _, err := a.namedModel(ctx, name)
	if err != nil {
		return err
	}
	if !a.decides(p.Type) {
		return badRequest("the provider '" + p.Slug + "' cannot answer decision questions; choose another model")
	}
	if _, err := a.requestTypes.Price(payKey, name); err != nil {
		return badRequest("the paying key cannot use this model: " + err.Error())
	}
	return nil
}

// checkRequestTypes turns a save into the row to store.
func (a *api) checkRequestTypes(ctx context.Context, in requestTypesInput) (store.RequestTypeSettings, error) {
	org := principalFrom(ctx).User.OrgID
	s := store.RequestTypeSettings{OrgID: org, Enabled: in.Enabled, Model: in.Model, Backup: in.Backup, PayKeyID: in.PayKeyID,
		Share: in.Share, KeyIDs: compact(in.KeyIDs), PolicyIDs: compact(in.PolicyIDs), Answers: ask.DefaultAnswers(),
		Compare: map[string]string{}}
	if in.Answers != nil {
		s.Answers = *in.Answers
	}
	if msg := ask.CheckAnswers(s.Answers); msg != "" {
		return s, badRequest(msg)
	}
	if s.Share < 1 || s.Share > 100 {
		return s, badRequest("share must be from 1 to 100 percent")
	}
	var err error
	if s.DailyCapNanoUSD, err = limitNanoUSD(in.DailyCapUSD); err != nil || s.DailyCapNanoUSD <= 0 {
		return s, badRequest("daily_cap_usd must be more than 0")
	}
	if len(s.KeyIDs) > maxRequestTypeKeys || len(s.PolicyIDs) > maxRequestTypeKeys {
		return s, badRequest("too many keys or policies")
	}
	if s.Enabled && len(s.KeyIDs)+len(s.PolicyIDs) == 0 {
		return s, badRequest("choose at least one key or limit policy")
	}
	keys, err := a.st.ListVirtualKeys(ctx, org)
	if err != nil {
		return s, mapStoreError(opRead, err)
	}
	has := func(id string) bool {
		return slices.ContainsFunc(keys, func(k store.VirtualKey) bool { return k.ID == id })
	}
	for _, id := range s.KeyIDs {
		if !has(id) {
			return s, invalidReference("a chosen key does not exist")
		}
	}
	policies, err := a.st.ListLimitPolicies(ctx, org)
	if err != nil {
		return s, mapStoreError(opRead, err)
	}
	for _, id := range s.PolicyIDs {
		if !slices.ContainsFunc(policies, func(p store.LimitPolicy) bool { return p.ID == id }) {
			return s, invalidReference("a chosen limit policy does not exist")
		}
	}
	if !has(s.PayKeyID) {
		return s, invalidReference("the paying key does not exist")
	}
	if err := a.checkDecisionModel(ctx, s.PayKeyID, s.Model); err != nil {
		return s, err
	}
	if s.Backup != "" {
		if s.Backup == s.Model {
			return s, badRequest("the backup must be another model")
		}
		if err := a.checkDecisionModel(ctx, s.PayKeyID, s.Backup); err != nil {
			return s, err
		}
	}
	for difficulty, name := range in.Compare {
		if name == "" {
			continue
		}
		if !slices.ContainsFunc(s.Answers.Difficulty, func(x store.RequestAnswer) bool { return x.Value == difficulty }) {
			return s, badRequest("compare takes difficulty answers as its names")
		}
		p, m, err := a.namedModel(ctx, name)
		if err != nil {
			return s, err
		}
		if _, ok := a.modelRates(p, m); !ok {
			return s, badRequest("the model '" + m.Name + "' has no price, so no estimate can be made with it")
		}
		s.Compare[difficulty] = name
	}
	return s, nil
}

// compact returns ids without blanks and repeats.
func compact(ids []string) []string {
	out := []string{}
	for _, id := range ids {
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func (a *api) putRequestTypes(w http.ResponseWriter, r *http.Request) error {
	var in requestTypesInput
	if err := decodeJSON(w, r, 64<<10, &in); err != nil {
		return err
	}
	prev, configured, err := a.savedRequestTypes(r.Context())
	if err != nil {
		return err
	}
	var s store.RequestTypeSettings
	if !in.Enabled && configured && prev.Enabled {
		// Switching off is always possible and keeps the rest as saved.
		s = prev
		s.Enabled = false
	} else {
		if a.requestTypes == nil {
			return errRequestTypesOff
		}
		if s, err = a.checkRequestTypes(r.Context(), in); err != nil {
			return err
		}
		to := receivers(s.Model, s.Backup)
		if s.Enabled && (!prev.Enabled || !slices.Equal(to, receivers(prev.Model, prev.Backup))) {
			got := compact(in.ConfirmReceiver)
			slices.Sort(got)
			if !slices.Equal(got, to) {
				return apiError{Status: http.StatusConflict, Code: codeConfirmRequired,
					Message: "request text will be sent to " + strings.Join(to, " and ") + "; confirm_receiver must name them"}
			}
		}
	}
	if s, err = a.st.PutRequestTypeSettings(r.Context(), s); err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusOK, requestTypesView(s, true))
	return nil
}

// listRequestTypeModels lists the models that can label: enabled, priced, and
// of a provider type with decisions.
func (a *api) listRequestTypeModels(w http.ResponseWriter, r *http.Request) error {
	ps, err := a.st.ListProviders(r.Context(), principalFrom(r.Context()).User.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	out := requestTypeModelListDTO{Data: []requestTypeModelDTO{}}
	for _, p := range ps {
		if !p.Enabled || !a.decides(p.Type) {
			continue
		}
		models, err := a.st.ListModels(r.Context(), p.ID)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		for _, m := range models {
			if rates, ok := a.modelRates(p, m); ok && m.Enabled {
				out.Data = append(out.Data, requestTypeModelDTO{Model: p.Slug + "/" + m.Name, Provider: p.Slug, ProviderName: p.Name,
					InputUSDPerMTok:  nanoUSD(rates.Cost(canonical.Usage{PromptTokens: 1e6, TotalTokens: 1e6})),
					OutputUSDPerMTok: nanoUSD(rates.Cost(canonical.Usage{CompletionTokens: 1e6, TotalTokens: 1e6}))})
			}
		}
	}
	slices.SortFunc(out.Data, func(x, y requestTypeModelDTO) int { return strings.Compare(x.Model, y.Model) })
	writeJSON(w, http.StatusOK, out)
	return nil
}

// estimateRequestTypes says what a setup would cost a day, from the chosen
// keys' requests of the last seven days.
func (a *api) estimateRequestTypes(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	share, err := strconv.Atoi(q.Get("share"))
	if err != nil || share < 1 || share > 100 {
		return badRequest("share must be from 1 to 100 percent")
	}
	p, m, err := a.namedModel(r.Context(), q.Get("model"))
	if err != nil {
		return err
	}
	keys, err := a.st.ListVirtualKeys(r.Context(), principalFrom(r.Context()).User.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	chosen := map[string]bool{}
	for _, k := range keys {
		if slices.Contains(q["key_id"], k.ID) || (k.PolicyID != nil && slices.Contains(q["policy_id"], *k.PolicyID)) {
			chosen[k.ID] = true
		}
	}
	var out requestTypeEstimateDTO
	if len(chosen) > 0 {
		now := a.now()
		rows, err := a.st.ListUsageRollups(r.Context(), store.RollupFilter{From: now.Add(-estimateWindow), To: now})
		if err != nil {
			return mapStoreError(opRead, err)
		}
		for _, row := range rows {
			if row.Tag == "" && chosen[row.KeyID] {
				out.Requests7d += row.Requests
			}
		}
	}
	if rates, ok := a.modelRates(p, m); ok && out.Requests7d > 0 {
		one := rates.Cost(canonical.Usage{PromptTokens: estimateInputTokens, CompletionTokens: estimateOutputTokens,
			TotalTokens: estimateInputTokens + estimateOutputTokens})
		daily := float64(out.Requests7d) / 7 * float64(share) / 100 * nanoUSD(one)
		out.DailyUSD = &daily
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// requestTypeNames maps the ids of a grouping to names.
func (a *api) requestTypeNames(ctx context.Context, group string) (map[string]string, error) {
	org, names := principalFrom(ctx).User.OrgID, map[string]string{}
	switch group {
	case reqtypes.GroupKey:
		keys, err := a.st.ListVirtualKeys(ctx, org)
		if err != nil {
			return nil, mapStoreError(opRead, err)
		}
		for _, k := range keys {
			names[k.ID] = k.Name
		}
	case reqtypes.GroupTeam:
		teams, err := a.st.ListTeams(ctx, org)
		if err != nil {
			return nil, mapStoreError(opRead, err)
		}
		for _, t := range teams {
			names[t.ID] = t.Name
		}
	case reqtypes.GroupServiceAccount:
		accounts, err := a.st.ListServiceAccounts(ctx, org)
		if err != nil {
			return nil, mapStoreError(opRead, err)
		}
		for _, s := range accounts {
			names[s.ID] = s.Name
		}
	}
	return names, nil
}

func (a *api) getRequestTypeSummary(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	group := query.Get("group")
	if group == "" {
		group = reqtypes.GroupKey
	}
	if !slices.Contains([]string{reqtypes.GroupKey, reqtypes.GroupTeam, reqtypes.GroupServiceAccount, reqtypes.GroupModel}, group) {
		return badRequest("group must be key, team, service_account or model")
	}
	delete(query, "group_by")
	q, err := parseAnalyticsQuery(query, a.now())
	if err != nil {
		return err
	}
	s, _, err := a.savedRequestTypes(r.Context())
	if err != nil {
		return err
	}
	compare := map[string]pricing.Rates{}
	for difficulty, name := range s.Compare {
		// A model since removed or left without a price is not compared.
		if p, m, err := a.namedModel(r.Context(), name); err == nil {
			if rates, ok := a.modelRates(p, m); ok {
				compare[difficulty] = rates
			}
		}
	}
	sum := reqtypes.NewSummary(group, compare)
	org := principalFrom(r.Context()).User.OrgID
	after, afterID := q.from, ""
	for {
		page, err := a.st.ListRequestLabels(r.Context(), org, after, afterID, q.to, labelPage)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		for _, l := range page {
			sum.Add(l)
		}
		if len(page) < labelPage {
			break
		}
		after, afterID = page[len(page)-1].CreatedAt, page[len(page)-1].ID
	}
	names, err := a.requestTypeNames(r.Context(), group)
	if err != nil {
		return err
	}
	out := requestTypeSummaryDTO{From: q.from, To: q.to, Group: group, Labelled: sum.Labelled, Private: sum.Private,
		Failed: sum.Failed, Groups: []requestTypeGroupDTO{}, Models: []requestTypeServedDTO{},
		LabelCostUSD: nanoUSD(sum.LabelCostNanoUSD), LabelMS: sum.LabelMillis()}
	out.DifficultyConfidence, out.KindConfidence = sum.Confidence()
	for _, id := range slices.Sorted(maps.Keys(sum.Groups)) {
		g, name := sum.Groups[id], names[id]
		if name == "" {
			name = id
		}
		out.Groups = append(out.Groups, requestTypeGroupDTO{ID: id, Name: name, Labelled: g.Labelled, Difficulty: g.Difficulty, Kinds: g.Kinds})
	}
	for _, m := range slices.Sorted(maps.Keys(sum.Models)) {
		out.Models = append(out.Models, requestTypeServedDTO{Model: m, Labelled: sum.Models[m]})
	}
	if a.requestTypes != nil {
		out.Dropped, out.Capped = a.requestTypes.Counters()
	}
	if saved, ok := sum.Saved(); ok {
		out.Estimate = &requestTypeSavingDTO{SavedUSD: nanoUSD(saved), Counted: sum.Counted, MinConfidence: reqtypes.MinSure}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// paidRequestTypes returns the saved setup for a check that makes paid calls.
func (a *api) paidRequestTypes(ctx context.Context) (store.RequestTypeSettings, error) {
	if a.requestTypes == nil {
		return store.RequestTypeSettings{}, errRequestTypesOff
	}
	s, ok, err := a.savedRequestTypes(ctx)
	if err == nil && !ok {
		err = apiError{Status: http.StatusConflict, Code: codeConflict, Message: "save a setup first"}
	}
	return s, err
}

func (a *api) tryRequestType(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Text string `json:"text"`
	}
	if err := decodeJSON(w, r, 256<<10, &in); err != nil {
		return err
	}
	if strings.TrimSpace(in.Text) == "" || len(in.Text) > maxTryText {
		return badRequest("text must be 1 to 20000 characters")
	}
	s, err := a.paidRequestTypes(r.Context())
	if err != nil {
		return err
	}
	got, private, err := a.requestTypes.Try(r.Context(), s, in.Text)
	switch {
	case errors.Is(err, reqtypes.ErrCapped):
		return apiError{Status: http.StatusConflict, Code: codeConflict, Message: "today's labelling cap is reached"}
	case err != nil:
		return apiError{Status: http.StatusBadGateway, Code: codeProviderRequestFailed,
			Message: "the decision model gave no answer; check the model and the paying key"}
	}
	writeJSON(w, http.StatusOK, requestTypeTryDTO{Private: private, Difficulty: got.Difficulty,
		DifficultyConfidence: got.DifficultyConfidence, Kind: got.Kind, KindConfidence: got.KindConfidence, Model: got.Model,
		CompareModel: s.Compare[got.Difficulty], CostUSD: nanoUSD(got.CostNanoUSD), MS: got.Millis})
	return nil
}

func (a *api) checkRequestTypeAccuracy(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Rows []reqtypes.Row `json:"rows"`
	}
	if err := decodeJSON(w, r, a.maxBody, &in); err != nil {
		return err
	}
	if len(in.Rows) > reqtypes.MaxAccuracyRows {
		return badRequest("at most 200 rows")
	}
	s, err := a.paidRequestTypes(r.Context())
	if err != nil {
		return err
	}
	builtin := len(in.Rows) == 0
	if builtin {
		in.Rows = reqtypes.BuiltinRows()
	}
	got := a.requestTypes.Accuracy(r.Context(), s, in.Rows)
	scores := func(in []reqtypes.Score) []requestTypeScoreDTO {
		out := []requestTypeScoreDTO{}
		for _, x := range in {
			out = append(out, requestTypeScoreDTO{Value: x.Value, Right: x.Right, Total: x.Total})
		}
		return out
	}
	writeJSON(w, http.StatusOK, requestTypeAccuracyDTO{Builtin: builtin, Rows: got.Rows, Run: got.Run, Unanswered: got.Unanswered,
		Private: got.Private, Difficulty: scores(got.Difficulty), Kinds: scores(got.Kinds), CostUSD: nanoUSD(got.CostNanoUSD),
		StoppedEarly: got.StoppedEarly, Capped: got.Capped})
	return nil
}
