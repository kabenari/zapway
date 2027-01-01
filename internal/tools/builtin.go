package tools

// The built-in tools. They only read, and only what the run's scope covers.
// None of them reads a prompt or a reply: the gateway's usage totals and
// request metadata have no field that holds one.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/modelwatch"
	"github.com/zapway/zapway/internal/skills"
	"github.com/zapway/zapway/internal/store"
)

type builtin struct {
	name, description, schema string
	run                       func(ctx context.Context, c *Catalog, s Scope, args []byte) (any, error)
}

var builtins = []builtin{
	// Run by the gateway itself before the model is asked; a model cannot call it.
	{skills.ComparisonTool, "Runs the benchmark the run's input describes and gives the skill its report. It spends the key's money.",
		`{"type":"object"}`, comparisonTool},
	{"usage_summary", "Requests, cost, tokens, errors and latency over the last days, grouped by model, provider, status or day.",
		`{"type":"object","properties":{"days":{"type":"integer","minimum":1,"maximum":90,"description":"How many days back; default 7."},"group_by":{"type":"string","enum":["model","provider","status","day"],"description":"Default model."}}}`,
		usageSummary},
	{"models_and_prices", "The models the paying key may use, with their prices in US dollars per 1M tokens.",
		`{"type":"object","properties":{}}`, modelsAndPrices},
	{"key_limits", "The paying key's rate limits, model rules, budgets with what is spent, and expiry.",
		`{"type":"object","properties":{}}`, keyLimits},
	{"model_watch", "Set-up models that were removed, are retiring, are missing in their region or are set up twice.",
		`{"type":"object","properties":{}}`, modelWatch},
	{"recent_errors", "Recent failed requests, grouped by model, provider, status and error kind. Metadata only: no prompts or replies.",
		`{"type":"object","properties":{"days":{"type":"integer","minimum":1,"maximum":30,"description":"Default 7."}}}`, recentErrors},
}

// Builtin describes a built-in tool.
type Builtin struct {
	Name, Description string
	Schema            json.RawMessage
}

// Builtins lists the built-in tools.
func Builtins() []Builtin {
	out := make([]Builtin, len(builtins))
	for i, b := range builtins {
		out[i] = Builtin{Name: b.name, Description: b.description, Schema: json.RawMessage(b.schema)}
	}
	return out
}

func usd(nano int64) float64 { return float64(nano) / 1e9 }

func comparisonTool(context.Context, *Catalog, Scope, []byte) (any, error) {
	return nil, toolError("the comparison is run by the gateway")
}

var errKeyGone = toolError("the paying key is no longer usable")

type usageRow struct {
	Group        string  `json:"group,omitempty"`
	Requests     int64   `json:"requests"`
	Errors       int64   `json:"errors"`
	CostUSD      float64 `json:"cost_usd"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	AvgLatencyMs int64   `json:"avg_latency_ms"`

	cost, latency int64
}

func (u *usageRow) add(r store.UsageRollup) {
	u.Requests += r.Requests
	if r.Status < 200 || r.Status >= 400 {
		u.Errors += r.Requests
	}
	u.cost += r.CostNanoUSD
	u.latency += r.LatencyMsSum
	u.InputTokens += r.InputTokens
	u.OutputTokens += r.OutputTokens
}

func (u *usageRow) close() {
	u.CostUSD = usd(u.cost)
	if u.Requests > 0 {
		u.AvgLatencyMs = u.latency / u.Requests
	}
}

func usageSummary(ctx context.Context, c *Catalog, s Scope, args []byte) (any, error) {
	var in struct {
		Days    int    `json:"days"`
		GroupBy string `json:"group_by"`
	}
	_ = json.Unmarshal(args, &in)
	if in.Days == 0 {
		in.Days = 7
	}
	if in.GroupBy == "" {
		in.GroupBy = "model"
	}
	// Whole days, so that two reads of one day answer alike.
	to := c.c.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	from := to.Add(-time.Duration(in.Days) * 24 * time.Hour)
	var total usageRow
	groups := map[string]*usageRow{}
	for start := from; start.Before(to); start = start.Add(24 * time.Hour) {
		end := start.Add(24 * time.Hour)
		if end.After(to) {
			end = to
		}
		rows, err := c.c.Store.ListUsageRollups(ctx, store.RollupFilter{From: start, To: end})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			// Tag rows repeat the totals.
			if r.Tag != "" || (!s.OrgWide && r.KeyID != s.KeyID) {
				continue
			}
			g := r.Model
			switch in.GroupBy {
			case "provider":
				g = r.Provider
			case "status":
				g = strconv.Itoa(r.Status)
			case "day":
				g = r.BucketStart.UTC().Format(time.DateOnly)
			case "model":
				g = r.Provider + "/" + r.Model
			}
			if groups[g] == nil {
				groups[g] = &usageRow{Group: g}
			}
			groups[g].add(r)
			total.add(r)
		}
	}
	list := make([]*usageRow, 0, len(groups))
	for _, g := range groups {
		g.close()
		list = append(list, g)
	}
	slices.SortFunc(list, func(a, b *usageRow) int {
		if in.GroupBy == "day" {
			return strings.Compare(a.Group, b.Group)
		}
		return cmp.Or(cmp.Compare(b.cost, a.cost), cmp.Compare(b.Requests, a.Requests), strings.Compare(a.Group, b.Group))
	})
	left := max(len(list)-100, 0)
	total.close()
	return map[string]any{"scope": scopeName(s), "from": from.Format(time.RFC3339), "to": to.Format(time.RFC3339),
		"total": total, "grouped_by": in.GroupBy, "groups": list[:len(list)-left], "groups_left_out": left}, nil
}

func scopeName(s Scope) string {
	if s.OrgWide {
		return "organisation"
	}
	return "this key"
}

func modelsAndPrices(_ context.Context, c *Catalog, s Scope, _ []byte) (any, error) {
	models, ok := c.c.Gateway.KeyModels(s.KeyID)
	if !ok {
		return nil, errKeyGone
	}
	type row struct {
		Model  string   `json:"model"`
		Input  *float64 `json:"input_usd_per_million_tokens"`
		Output *float64 `json:"output_usd_per_million_tokens"`
	}
	out := []row{}
	for _, m := range models {
		r := row{Model: m.Slug}
		if m.Priced {
			in, o := usd(m.InputNano), usd(m.OutputNano)
			r.Input, r.Output = &in, &o
		}
		out = append(out, r)
		if len(out) == 300 {
			break
		}
	}
	return map[string]any{"models": out, "models_left_out": len(models) - len(out)}, nil
}

func keyLimits(ctx context.Context, c *Catalog, s Scope, _ []byte) (any, error) {
	info, ok := c.c.Gateway.KeyInfo(s.KeyID)
	if !ok {
		return nil, errKeyGone
	}
	all, err := c.c.Store.ListBudgets(ctx)
	if err != nil {
		return nil, err
	}
	type budget struct {
		Scope    string  `json:"scope"`
		Period   string  `json:"period"`
		LimitUSD float64 `json:"limit_usd"`
		SpentUSD float64 `json:"spent_usd"`
		ResetsAt string  `json:"resets_at,omitempty"`
	}
	budgets := []budget{}
	for _, b := range all {
		mine := (b.ScopeType == store.ScopeKey && b.ScopeID == info.KeyID) ||
			(b.ScopeType == store.ScopeTeam && b.ScopeID == info.TeamID && info.TeamID != "") ||
			(b.ScopeType == store.ScopeOrg && b.ScopeID == info.OrgID) ||
			(b.ScopeType == store.ScopeShared && slices.Contains(info.SharedBudgetIDs, b.ScopeID))
		if !mine {
			continue
		}
		row := budget{Scope: string(b.ScopeType), Period: string(b.Period), LimitUSD: usd(b.LimitNanoUSD), SpentUSD: usd(b.SpentNanoUSD)}
		if !b.ResetAt.IsZero() {
			if !b.ResetAt.After(c.c.Now()) {
				row.SpentUSD = 0
			} else {
				row.ResetsAt = b.ResetAt.UTC().Format(time.RFC3339)
			}
		}
		budgets = append(budgets, row)
	}
	out := map[string]any{"requests_per_minute": info.RPM, "tokens_per_minute": info.TPM, "allowed_models": info.AllowLists,
		"denied_models": info.Denied, "request_logging": info.RequestLogging, "budgets": budgets}
	if !info.ExpiresAt.IsZero() {
		out["expires_at"] = info.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return out, nil
}

// usable reports whether one of the names ("provider/model") is in the key's
// list, which already applies its rules.
func usable(models []dataplane.KeyModel, names []string) bool {
	return slices.ContainsFunc(models, func(m dataplane.KeyModel) bool {
		return slices.ContainsFunc(names, func(n string) bool { ok, _ := path.Match(n, m.Slug); return ok || n == m.Slug })
	})
}

func modelWatch(ctx context.Context, c *Catalog, s Scope, _ []byte) (any, error) {
	report, err := modelwatch.Build(ctx, modelwatch.Deps{Store: c.c.Store, Pricing: c.c.Pricing, Now: c.c.Now}, s.OrgID)
	if err != nil {
		return nil, err
	}
	var models []dataplane.KeyModel
	if !s.OrgWide {
		var ok bool
		if models, ok = c.c.Gateway.KeyModels(s.KeyID); !ok {
			return nil, errKeyGone
		}
	}
	type problem struct {
		Problem     string   `json:"problem"`
		Models      []string `json:"models"`
		Region      string   `json:"region,omitempty"`
		Shutdown    string   `json:"shutdown_date,omitempty"`
		DateSource  string   `json:"date_source,omitempty"`
		Replacement string   `json:"suggested_replacement,omitempty"`
	}
	out := []problem{}
	for _, p := range report.Problems {
		if !s.OrgWide && !usable(models, p.Models) {
			continue
		}
		row := problem{Problem: p.Kind, Models: p.Models, Region: p.Region, DateSource: p.DateSource}
		if !p.ShutdownAt.IsZero() {
			row.Shutdown = p.ShutdownAt.UTC().Format(time.DateOnly)
		}
		if p.Replacement != nil {
			row.Replacement = p.Replacement.UpstreamID
		}
		out = append(out, row)
	}
	return map[string]any{"scope": scopeName(s), "problems": out}, nil
}

// recentKept bounds how many recent requests are read.
const recentKept = 1000

func recentErrors(ctx context.Context, c *Catalog, s Scope, args []byte) (any, error) {
	var in struct {
		Days int `json:"days"`
	}
	_ = json.Unmarshal(args, &in)
	if in.Days == 0 {
		in.Days = 7
	}
	key := s.KeyID
	if s.OrgWide {
		key = ""
	} else if key == "" {
		return nil, errors.New("tools: a scope needs a key")
	}
	rows, err := c.c.Store.ListRecentRequests(ctx, s.OrgID, key, recentKept)
	if err != nil {
		return nil, err
	}
	type group struct {
		Model  string `json:"model"`
		Status int    `json:"status"`
		Kind   string `json:"error_kind"`
		Count  int    `json:"count"`
		Last   string `json:"last_seen"`
	}
	since := c.c.Now().Add(-time.Duration(in.Days) * 24 * time.Hour)
	seen := map[string]*group{}
	read, bad := 0, 0
	for _, r := range rows { // newest first
		if r.TS.Before(since) {
			continue
		}
		read++
		if r.Status >= 200 && r.Status < 400 && r.ErrorKind == "" {
			continue
		}
		bad++
		model := r.Provider + "/" + r.Model
		k := model + "|" + strconv.Itoa(r.Status) + "|" + r.ErrorKind
		if seen[k] == nil {
			seen[k] = &group{Model: model, Status: r.Status, Kind: r.ErrorKind, Last: r.TS.UTC().Format(time.RFC3339)}
		}
		seen[k].Count++
	}
	list := make([]*group, 0, len(seen))
	for _, g := range seen {
		list = append(list, g)
	}
	slices.SortFunc(list, func(a, b *group) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.Model, b.Model), cmp.Compare(a.Status, b.Status))
	})
	return map[string]any{"scope": scopeName(s), "requests_looked_at": read, "failed": bad, "groups": list[:min(len(list), 50)]}, nil
}
