package admin

import (
	"encoding/json"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// Response types. They are separate from the store types so that a field
// added to a store row never reaches the API by accident (secret material in
// particular: there is no field here that could carry it).

type userDTO struct {
	ID    string `json:"id"`
	OrgID string `json:"org_id"`
	Email string `json:"email"`
	Name  string `json:"name"`
	Role  string `json:"role"`
	// TwoStep is whether two-step login is on; TwoStepRequired that the user
	// must set it up before anything else. Only me, login and the user list
	// say.
	TwoStep         bool `json:"two_step"`
	TwoStepRequired bool `json:"two_step_required"`
}

func toUserDTO(u store.User) userDTO {
	return userDTO{ID: u.ID, OrgID: u.OrgID, Email: u.Email, Name: u.Name, Role: string(u.Role)}
}

type providerDTO struct {
	ID        string          `json:"id"`
	Slug      string          `json:"slug"`
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	BaseURL   string          `json:"base_url"`
	Settings  json.RawMessage `json:"settings"`
	Enabled   bool            `json:"enabled"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

func toProviderDTO(p store.Provider) providerDTO {
	return providerDTO{ID: p.ID, Slug: p.Slug, Type: p.Type, Name: p.Name, BaseURL: p.BaseURL,
		Settings: orRaw(p.Settings, "{}"), Enabled: p.Enabled,
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC()}
}

type credentialDTO struct {
	ID         string    `json:"id"`
	ProviderID string    `json:"provider_id"`
	Label      string    `json:"label"`
	Weight     int       `json:"weight"`
	Enabled    bool      `json:"enabled"`
	KeyVersion int       `json:"key_version"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func toCredentialDTO(c store.ProviderCredential) credentialDTO {
	return credentialDTO{ID: c.ID, ProviderID: c.ProviderID, Label: c.Label, Weight: c.Weight,
		Enabled: c.Enabled, KeyVersion: c.KeyVersion, CreatedAt: c.CreatedAt.UTC(), UpdatedAt: c.UpdatedAt.UTC()}
}

type modelDTO struct {
	ID              string          `json:"id"`
	ProviderID      string          `json:"provider_id"`
	Name            string          `json:"name"`
	Slug            string          `json:"slug"`
	UpstreamID      string          `json:"upstream_id"`
	PricingOverride json.RawMessage `json:"pricing_override"`
	Capabilities    json.RawMessage `json:"capabilities"`
	Enabled         bool            `json:"enabled"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

func toModelDTO(m store.Model, providerSlug string) modelDTO {
	return modelDTO{ID: m.ID, ProviderID: m.ProviderID, Name: m.Name, Slug: providerSlug + "/" + m.Name,
		UpstreamID: m.UpstreamID, PricingOverride: orRaw(m.PricingOverride, "{}"),
		Capabilities: orRaw(m.Capabilities, "[]"), Enabled: m.Enabled,
		CreatedAt: m.CreatedAt.UTC(), UpdatedAt: m.UpdatedAt.UTC()}
}

type keyDTO struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Prefix           string          `json:"prefix"`
	UserID           *string         `json:"user_id"`
	TeamID           *string         `json:"team_id"`
	ServiceAccountID *string         `json:"service_account_id"`
	ConfigID         *string         `json:"config_id"`
	Metadata         json.RawMessage `json:"metadata"`
	Disabled         bool            `json:"disabled"`
	ExpiresAt        *time.Time      `json:"expires_at"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
	// HasLimits is false for a key the data plane refuses until limits are set.
	HasLimits bool `json:"has_limits"`
	// BudgetIDs are the shared budgets the key draws from.
	BudgetIDs []string `json:"budget_ids"`
	// PolicyID is the limit policy the key is on, null for limits of its own.
	PolicyID *string `json:"policy_id"`
}

func toKeyDTO(k store.VirtualKey, hasLimits bool) keyDTO {
	d := keyDTO{ID: k.ID, Name: k.Name, Prefix: k.KeyPrefix, UserID: k.UserID, TeamID: k.TeamID,
		ConfigID: k.ConfigID, ServiceAccountID: k.ServiceAccountID, Metadata: orRaw(k.Metadata, "{}"), Disabled: k.Disabled,
		CreatedAt: k.CreatedAt.UTC(), UpdatedAt: k.UpdatedAt.UTC(), HasLimits: hasLimits, BudgetIDs: []string{}, PolicyID: k.PolicyID}
	if !k.ExpiresAt.IsZero() {
		t := k.ExpiresAt.UTC()
		d.ExpiresAt = &t
	}
	return d
}

// keyCreatedDTO is the one response that carries the plaintext key.
type keyCreatedDTO struct {
	keyDTO
	Key string `json:"key"`
}

func orRaw(b json.RawMessage, def string) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage(def)
	}
	return b
}

// accountDTO is a user as the /users endpoints show it. It has no field for
// the password hash.
type accountDTO struct {
	userDTO
	Disabled    bool       `json:"disabled"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	LastLoginAt *time.Time `json:"last_login_at"`
}

func toAccountDTO(u store.User) accountDTO {
	d := accountDTO{userDTO: toUserDTO(u), Disabled: u.Disabled, CreatedAt: u.CreatedAt.UTC(), UpdatedAt: u.UpdatedAt.UTC()}
	if !u.LastLoginAt.IsZero() {
		t := u.LastLoginAt.UTC()
		d.LastLoginAt = &t
	}
	return d
}

type teamDTO struct {
	ID        string    `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func toTeamDTO(t store.Team) teamDTO {
	return teamDTO{ID: t.ID, Slug: t.Slug, Name: t.Name, CreatedAt: t.CreatedAt.UTC(), UpdatedAt: t.UpdatedAt.UTC()}
}

type teamMemberDTO struct {
	UserID    string    `json:"user_id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}
