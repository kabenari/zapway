package security

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

const (
	unusedAfter   = 30 * day
	oldCredential = 90 * day

	kindNoLimits      = "key_no_limits"
	kindUnused        = "key_unused"
	kindPlainHTTP     = "provider_plain_http"
	kindOldCredential = "credential_old" //nolint:gosec // G101 false positive: a finding kind, not a credential
)

// isSetting reports whether findings of kind describe a setting, which is
// resolved when it no longer holds.
func isSetting(kind string) bool {
	return slices.Contains([]string{kindNoLimits, kindUnused, kindPlainHTTP, kindOldCredential, kindVulnerable}, kind)
}

// settings checks the org's keys, providers and credentials.
func (w *Worker) settings(ctx context.Context, orgID string, keys []store.VirtualKey, usage map[string]series, now time.Time) ([]finding, error) {
	var out []finding
	add := func(kind string, sev store.Severity, subjectType, id, title string, detail map[string]any) {
		out = append(out, finding{kind: kind, severity: sev, subjectType: subjectType, subjectID: id,
			dedup: kind + ":" + id, title: title, detail: detail, seen: now})
	}
	snap, engine := w.o.Snapshots.Current(), policy.NewEngine()
	for _, k := range keys {
		if k.Disabled || (!k.ExpiresAt.IsZero() && !k.ExpiresAt.After(now)) {
			continue
		}
		detail := map[string]any{"key_id": k.ID, "key_name": k.Name}
		if missing := missingLimits(snap, engine, k.ID); len(missing) > 0 {
			sev := store.SeverityLow
			if slices.Contains(missing, "budget") {
				sev = store.SeverityMedium
			}
			add(kindNoLimits, sev, "key", k.ID, fmt.Sprintf("Key %q has no %s", k.Name, strings.Join(missing, " and no ")),
				map[string]any{"key_id": k.ID, "key_name": k.Name, "missing": missing})
		}
		if now.Sub(k.CreatedAt) >= unusedAfter && !usedSince(usage[k.ID], now.Add(-unusedAfter)) {
			add(kindUnused, store.SeverityLow, "key", k.ID,
				fmt.Sprintf("Key %q has not been used for %d days", k.Name, int(unusedAfter/day)), detail)
		}
	}

	providers, err := w.o.Store.ListProviders(ctx, orgID)
	if err != nil {
		return nil, err
	}
	for _, p := range providers {
		if !p.Enabled {
			continue
		}
		if host, ok := plainHTTPHost(p.BaseURL); ok {
			sev := store.SeverityHigh
			if ip := net.ParseIP(host); (ip != nil && ip.IsPrivate()) || (ip == nil && !strings.Contains(host, ".")) {
				sev = store.SeverityLow // inside the operator's own network
			}
			add(kindPlainHTTP, sev, "provider", p.ID, fmt.Sprintf("Provider %q is reached over plain HTTP", p.Name),
				map[string]any{"provider_id": p.ID, "slug": p.Slug, "host": host})
		}
		creds, err := w.o.Store.ListCredentials(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, c := range creds {
			if c.Enabled && now.Sub(c.UpdatedAt) >= oldCredential {
				add(kindOldCredential, store.SeverityLow, "credential", c.ID,
					fmt.Sprintf("A credential of provider %q has not changed for %d days", p.Name, int(now.Sub(c.UpdatedAt)/day)),
					map[string]any{"provider_id": p.ID, "credential_id": c.ID, "label": c.Label, "updated_at": c.UpdatedAt.Format(time.RFC3339)})
			}
		}
	}
	return out, nil
}

// missingLimits names what nothing limits for the key, judged by the same
// policy engine the data plane uses. A key the data plane refuses has nothing
// missing.
func missingLimits(snap *snapshot.Snapshot, engine *policy.Engine, keyID string) []string {
	key, ok := snap.KeyByID(keyID)
	if !ok {
		return nil
	}
	eff, err := engine.Resolve(snap, key)
	if err != nil || !eff.Complete() {
		return nil
	}
	var missing []string
	if eff.RPM() == 0 && eff.TPM() == 0 {
		missing = append(missing, "rate limit")
	}
	budgeted := len(snap.Budgets(store.ScopeKey, key.ID))+len(snap.Budgets(store.ScopeOrg, key.OrgID))+
		len(snap.Budgets(store.ScopeTeam, key.TeamID))+len(snap.Budgets(store.ScopeServiceAccount, key.ServiceAccountID)) > 0
	for _, b := range snap.SharedBudgets(key.ID) {
		budgeted = budgeted || (b.ProviderID == "" && len(snap.Budgets(store.ScopeShared, b.ID)) > 0)
	}
	if !budgeted {
		missing = append(missing, "budget")
	}
	return missing
}

func usedSince(s series, since time.Time) bool {
	for t := range s {
		if t >= since.Unix() {
			return true
		}
	}
	return false
}

// plainHTTPHost returns the host of an http:// URL that leaves this machine.
func plainHTTPHost(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return "", false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	ip := net.ParseIP(host)
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || (ip != nil && ip.IsLoopback()) {
		return "", false
	}
	return host, true
}

// OldCredential is the age from which a provider credential counts as old.
const OldCredential = oldCredential

// MissingLimits names what nothing limits for the key: "rate limit", "budget".
func MissingLimits(snap *snapshot.Snapshot, keyID string) []string {
	return missingLimits(snap, policy.NewEngine(), keyID)
}

// PlainHTTPHost returns the host of an http:// URL that leaves this machine.
func PlainHTTPHost(raw string) (string, bool) { return plainHTTPHost(raw) }
