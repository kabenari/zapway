package sqlstore

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// Timestamps are stored as Unix milliseconds. Zero means "never" or "unset"
// and maps to the zero time.Time.

func toMS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMS(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// tsOr returns t in milliseconds, or def when t is unset.
func tsOr(t, def time.Time) int64 {
	if t.IsZero() {
		return def.UnixMilli()
	}
	return t.UnixMilli()
}

// idOr returns id, or a fresh ID with prefix when id is empty.
func idOr(id, prefix string) string {
	if id == "" {
		return store.NewID(prefix)
	}
	return id
}

func intOr(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func nullStr(p *string) sql.NullString {
	if p == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *p, Valid: true}
}

func strPtr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	s := n.String
	return &s
}

// jsonText validates a JSON document and returns it as text. Empty input
// becomes "{}". The store never interprets the content.
func jsonText(field string, raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "{}", nil
	}
	if !json.Valid(raw) {
		return "", fmt.Errorf("%w: %s is not valid JSON", store.ErrInvalid, field)
	}
	return string(raw), nil
}

func jsonRaw(s string) json.RawMessage { return json.RawMessage(s) }

func required(field, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%w: %s is required", store.ErrInvalid, field)
	}
	return nil
}

// one converts a single-row result, mapping its error.
func one[R, T any](d dialect, op string, row R, err error, conv func(R) T) (T, error) {
	if err != nil {
		var zero T
		return zero, d.mapErr(op, err)
	}
	return conv(row), nil
}

// many converts a multi-row result. It returns an empty, non-nil slice for no
// rows and never (nil, nil) on error.
func many[R, T any](d dialect, op string, rows []R, err error, conv func(R) T) ([]T, error) {
	if err != nil {
		return nil, d.mapErr(op, err)
	}
	out := make([]T, len(rows))
	for i, r := range rows {
		out[i] = conv(r)
	}
	return out, nil
}

func orgFrom(r sqlcgen.Org) store.Org {
	return store.Org{ID: r.ID, Slug: r.Slug, Name: r.Name, CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt)}
}

func userFrom(r sqlcgen.User) store.User {
	return store.User{
		ID: r.ID, OrgID: r.OrgID, Email: r.Email, Name: r.Name, Role: store.Role(r.Role),
		AuthSource: r.AuthSource, ExternalID: r.ExternalID, PasswordHash: r.PasswordHash,
		Disabled: r.Disabled, CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
		LastLoginAt: fromMS(r.LastLoginAt),
	}
}

func teamFrom(r sqlcgen.Team) store.Team {
	return store.Team{ID: r.ID, OrgID: r.OrgID, Slug: r.Slug, Name: r.Name, CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt)}
}

func memberFrom(r sqlcgen.TeamMember) store.TeamMember {
	return store.TeamMember{TeamID: r.TeamID, UserID: r.UserID, Role: store.Role(r.Role), CreatedAt: fromMS(r.CreatedAt)}
}

func serviceAccountFrom(r sqlcgen.ServiceAccount) store.ServiceAccount {
	return store.ServiceAccount{
		ID: r.ID, OrgID: r.OrgID, TeamID: r.TeamID, Name: r.Name, Disabled: r.Disabled, CreatedBy: r.CreatedBy,
		CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

func keyFrom(r sqlcgen.VirtualKey) store.VirtualKey {
	return store.VirtualKey{
		ID: r.ID, OrgID: r.OrgID, Name: r.Name, KeyHash: r.KeyHash, KeyPrefix: r.KeyPrefix,
		UserID: strPtr(r.UserID), TeamID: strPtr(r.TeamID), ConfigID: strPtr(r.ConfigID),
		Metadata: jsonRaw(r.Metadata), Disabled: r.Disabled, ExpiresAt: fromMS(r.ExpiresAt),
		ServiceAccountID: strPtr(r.ServiceAccountID), PolicyID: strPtr(r.PolicyID),
		CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

func providerFrom(r sqlcgen.Provider) store.Provider {
	return store.Provider{
		ID: r.ID, OrgID: r.OrgID, Slug: r.Slug, Type: r.Type, Name: r.Name, BaseURL: r.BaseUrl,
		Settings: jsonRaw(r.Settings), Enabled: r.Enabled, CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

func credentialFrom(r sqlcgen.ProviderCredential) store.ProviderCredential {
	return store.ProviderCredential{
		ID: r.ID, ProviderID: r.ProviderID, Label: r.Label, Ciphertext: r.Ciphertext,
		KeyVersion: int(r.KeyVersion), Weight: int(r.Weight), Enabled: r.Enabled,
		CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

func modelFrom(r sqlcgen.Model) store.Model {
	return store.Model{
		ID: r.ID, ProviderID: r.ProviderID, Name: r.Name, UpstreamID: r.UpstreamID,
		PricingOverride: jsonRaw(r.PricingOverride), Capabilities: jsonRaw(r.Capabilities),
		Enabled: r.Enabled, CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

func aliasFrom(r sqlcgen.Alias) store.Alias {
	return store.Alias{ID: r.ID, OrgID: r.OrgID, Name: r.Name, ConfigID: r.ConfigID, CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt)}
}

func configFrom(r sqlcgen.Config) store.Config {
	return store.Config{
		ID: r.ID, OrgID: r.OrgID, Name: r.Name, Body: jsonRaw(r.Body), Version: int(r.Version),
		CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

func policyFrom(r sqlcgen.Policy) store.Policy {
	return store.Policy{
		ID: r.ID, ScopeType: store.ScopeType(r.ScopeType), ScopeID: r.ScopeID, Body: jsonRaw(r.Body),
		CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

func budgetFrom(r sqlcgen.Budget) store.Budget {
	return store.Budget{
		ID: r.ID, ScopeType: store.ScopeType(r.ScopeType), ScopeID: r.ScopeID, Period: store.Period(r.Period),
		LimitNanoUSD: r.LimitNanousd, SpentNanoUSD: r.SpentNanousd, ResetAt: fromMS(r.ResetAt),
		CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

func auditFrom(r sqlcgen.AuditEvent) store.AuditEvent {
	return store.AuditEvent{
		ID: r.ID, TS: fromMS(r.Ts), ActorType: r.ActorType, ActorID: r.ActorID, Action: r.Action,
		ResourceType: r.ResourceType, ResourceID: r.ResourceID, Detail: jsonRaw(r.Detail), IP: r.Ip, OrgID: r.OrgID,
	}
}

func rollupFrom(r sqlcgen.UsageRollup) store.UsageRollup {
	return store.UsageRollup{
		Granularity: store.Granularity(r.Granularity), BucketStart: time.Unix(r.BucketStart, 0).UTC(),
		KeyID: r.KeyID, UserID: r.UserID, TeamID: r.TeamID, Provider: r.Provider, Model: r.Model,
		Status: int(r.Status), Tag: r.Tag,
		Requests: r.Requests, CacheHits: r.CacheHits, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
		CachedTokens: r.CachedTokens, CostNanoUSD: r.CostNanousd, LatencyMsSum: r.LatencyMsSum,
		LimitRejections: r.LimitRejections,
		LatencyBuckets: [10]int64{
			r.LatLe50ms, r.LatLe100ms, r.LatLe250ms, r.LatLe500ms, r.LatLe1s,
			r.LatLe2500ms, r.LatLe5s, r.LatLe10s, r.LatLe30s, r.LatGt30s,
		},
	}
}
