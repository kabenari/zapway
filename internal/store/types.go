package store

import (
	"encoding/json"
	"log/slog"
	"time"
)

// Role is a user's or team member's role. The set is validated in Go and not
// by a database CHECK, so enterprise can add custom roles later.
type Role string

// Built-in roles.
const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
	RoleViewer Role = "viewer"
)

// Valid reports whether r is a built-in role.
func (r Role) Valid() bool {
	switch r {
	case RoleAdmin, RoleMember, RoleViewer:
		return true
	}
	return false
}

// ScopeType names the kind of owner a policy or budget attaches to. The scope
// is polymorphic, so the tables hold no foreign key for it.
type ScopeType string

// Policy and budget scopes.
const (
	ScopeOrg  ScopeType = "org"
	ScopeTeam ScopeType = "team"
	ScopeKey  ScopeType = "key"
	// ScopeServiceAccount sits between the team and key scopes.
	ScopeServiceAccount ScopeType = "service_account"
)

// Valid reports whether s is a known scope type.
func (s ScopeType) Valid() bool {
	switch s {
	case ScopeOrg, ScopeTeam, ScopeKey, ScopeServiceAccount, ScopeShared:
		return true
	}
	return false
}

// Period is the reset period of a budget.
type Period string

// Budget periods.
const (
	PeriodDaily   Period = "daily"
	PeriodWeekly  Period = "weekly"
	PeriodMonthly Period = "monthly"
	PeriodTotal   Period = "total"
)

// Valid reports whether p is a known budget period.
func (p Period) Valid() bool {
	switch p {
	case PeriodDaily, PeriodWeekly, PeriodMonthly, PeriodTotal:
		return true
	}
	return false
}

// Granularity is the bucket width of a usage rollup row.
type Granularity string

// Rollup granularities.
const (
	GranularityMinute Granularity = "minute"
	GranularityHour   Granularity = "hour"
	GranularityDay    Granularity = "day"
)

// Valid reports whether g is a known granularity.
func (g Granularity) Valid() bool {
	return g.Width() > 0
}

// Width returns the bucket width, or zero for an unknown granularity.
func (g Granularity) Width() time.Duration {
	switch g {
	case GranularityMinute:
		return time.Minute
	case GranularityHour:
		return time.Hour
	case GranularityDay:
		return 24 * time.Hour
	}
	return 0
}

// Org is a tenant.
type Org struct {
	ID        string
	Slug      string
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// User is a person who can sign in to the admin plane.
type User struct {
	ID    string
	OrgID string
	// Email is lower-cased by the store.
	Email string
	Name  string
	Role  Role
	// AuthSource is "local" or an SSO connection kind.
	AuthSource string
	// ExternalID is the identity provider's subject, empty for local users.
	ExternalID string
	// PasswordHash is opaque to the store; WI-10 defines the algorithm.
	PasswordHash string
	Disabled     bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
	// LastLoginAt is the zero time until the first login.
	LastLoginAt time.Time
}

// Team groups users inside an org.
type Team struct {
	ID        string
	OrgID     string
	Slug      string
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// TeamMember links a user to a team.
type TeamMember struct {
	TeamID    string
	UserID    string
	Role      Role
	CreatedAt time.Time
}

// ServiceAccount is a non-human identity owned by a team. It has keys, a policy
// and budgets of its own and no way to sign in.
type ServiceAccount struct {
	ID       string
	OrgID    string
	TeamID   string
	Name     string
	Disabled bool
	// CreatedBy is the id of the user who created it, kept as a record only.
	CreatedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// VirtualKey is a gateway API key. Only its hash and display prefix are stored.
type VirtualKey struct {
	ID    string
	OrgID string
	Name  string
	// KeyHash is the lowercase hex SHA-256 of the key, computed by
	// secrets.HashKey.
	KeyHash string
	// KeyPrefix is the display prefix, for example "gw-a1b2c3", computed by
	// secrets.DisplayPrefix.
	KeyPrefix string
	UserID    *string
	TeamID    *string
	ConfigID  *string
	// ServiceAccountID is set for a service account's key, which has no
	// UserID. It is fixed at creation: UpdateVirtualKey ignores it.
	ServiceAccountID *string
	// PolicyID is the limit policy the key is on; nil for a key that states its
	// own limits.
	PolicyID *string
	Metadata json.RawMessage
	Disabled bool
	// ExpiresAt is the zero time for a key that never expires.
	ExpiresAt time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Provider is an upstream AI provider configured by an admin.
type Provider struct {
	ID    string
	OrgID string
	// Slug contains no "/", because model slugs split on the first "/" only.
	Slug    string
	Type    string
	Name    string
	BaseURL string
	// Settings holds non-secret fields only (region, API version, auth mode).
	Settings  json.RawMessage
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ProviderCredential is one encrypted upstream credential of a provider.
type ProviderCredential struct {
	ID         string
	ProviderID string
	Label      string
	// Ciphertext is opaque to the store; it is produced by
	// secrets.Cipher.Encrypt, bound to this row's ID as AAD. It is never
	// formatted, logged or serialised (see String, GoString, LogValue).
	Ciphertext string `json:"-"`
	KeyVersion int
	Weight     int
	Enabled    bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

const redacted = "[redacted]"

// String returns a representation that omits the ciphertext.
func (c ProviderCredential) String() string {
	return "ProviderCredential{ID:" + c.ID + " ProviderID:" + c.ProviderID + " Label:" + c.Label + " Ciphertext:" + redacted + "}"
}

// GoString implements fmt.GoStringer and omits the ciphertext.
func (c ProviderCredential) GoString() string { return c.String() }

// LogValue implements slog.LogValuer and omits the ciphertext.
func (c ProviderCredential) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("id", c.ID),
		slog.String("provider_id", c.ProviderID),
		slog.String("label", c.Label),
		slog.String("ciphertext", redacted),
		slog.Int("key_version", c.KeyVersion),
		slog.Int("weight", c.Weight),
		slog.Bool("enabled", c.Enabled),
	)
}

// Model is a model offered by a provider.
type Model struct {
	ID         string
	ProviderID string
	// Name may contain "/" (for example "meta-llama/Llama-3.1-8B").
	Name            string
	UpstreamID      string
	PricingOverride json.RawMessage
	Capabilities    json.RawMessage
	Enabled         bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Config is a routing config document. Its body is opaque here and owned by
// WI-16 and WI-24.
type Config struct {
	ID    string
	OrgID string
	Name  string
	Body  json.RawMessage
	// Version starts at 1 and increases on every update.
	Version   int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Alias is a stable model name that points at a config.
type Alias struct {
	ID    string
	OrgID string
	// Name contains no "/".
	Name      string
	ConfigID  string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Policy is the access policy attached to one scope. Its body is opaque here
// and owned by WI-14.
type Policy struct {
	ID        string
	ScopeType ScopeType
	ScopeID   string
	Body      json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Budget is a spend limit attached to one scope and period. The reserve and
// settle logic is WI-15; the store only holds the row.
type Budget struct {
	ID           string
	ScopeType    ScopeType
	ScopeID      string
	Period       Period
	LimitNanoUSD int64
	SpentNanoUSD int64
	// ResetAt is the zero time until a reset is scheduled.
	ResetAt   time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// BudgetSpend is the live spend of one budget, as written by the admission
// flusher.
type BudgetSpend struct {
	ScopeType    ScopeType
	ScopeID      string
	Period       Period
	SpentNanoUSD int64
	ResetAt      time.Time // zero = none
}

// BudgetAlert names one alert: a threshold of one budget in one period.
type BudgetAlert struct {
	ScopeType ScopeType
	ScopeID   string
	Period    Period
	ResetAt   time.Time // end of the period; zero for a total budget
	Threshold int       // percent of the limit
}

// ResponseRef names a stored response as one virtual key sees it.
type ResponseRef struct {
	KeyID      string
	ResponseID string
}

// ResponseAffinity says where a stored response lives. It holds no content.
type ResponseAffinity struct {
	ResponseRef
	OrgID        string
	ProviderID   string
	CredentialID string // "" when the provider uses none
	Slug         string // provider/model that served it
	Tokens       int64  // total tokens of that response, history included
	ExpiresAt    time.Time
}

// AuditEvent records one administrative action. Detail must never hold
// secrets or request/response bodies.
type AuditEvent struct {
	ID           string
	OrgID        string
	TS           time.Time
	ActorType    string
	ActorID      string
	Action       string
	ResourceType string
	ResourceID   string
	Detail       json.RawMessage
	IP           string
}

// AuditFilter selects audit events. Zero fields match everything. Events are
// returned newest first.
type AuditFilter struct {
	OrgID        string
	ResourceType string
	ResourceID   string
	// BeforeTS and BeforeID page past an event: only older ones are returned.
	BeforeTS time.Time
	BeforeID string

	Since   time.Time // inclusive
	Until   time.Time // exclusive
	ActorID string
	Action  string
	Limit   int // default 100 when zero, capped at 1001
}

// RollupFilter selects usage rollups. An empty Granularity matches all. A zero
// From or To leaves that side open. BucketStart is matched in [From, To).
type RollupFilter struct {
	Granularity Granularity
	From        time.Time
	To          time.Time
}

// LatencyBoundsMs are the inclusive upper bounds of the first nine latency
// buckets. The tenth bucket counts everything slower.
var LatencyBoundsMs = [9]int64{50, 100, 250, 500, 1000, 2500, 5000, 10000, 30000}

// LatencyBucket returns the index in UsageRollup.LatencyBuckets for a latency.
func LatencyBucket(ms int64) int {
	for i, bound := range LatencyBoundsMs {
		if ms <= bound {
			return i
		}
	}
	return len(LatencyBoundsMs)
}

// UsageRollup is one row of pre-aggregated usage. Empty string and zero
// dimension values mean "none". Rows hold no foreign keys, so history
// survives the deletion of keys, users and teams.
//
// Tag policy (decided in WI-9): the schema has one Tag column. The usage
// pipeline writes, for every request, one total row with Tag == "" and up to
// four slice rows with Tag == "key=value", one per tag. Each slice row carries
// the same counters as the total row, so slice rows overlap the total row.
// Reader rule: summing across all Tag values double-counts. Reads for totals
// must filter Tag == ""; reads grouped by tag must filter Tag != "".
type UsageRollup struct {
	Granularity Granularity
	// BucketStart is truncated to the granularity (UTC) by the store.
	BucketStart time.Time
	KeyID       string
	UserID      string
	TeamID      string
	Provider    string
	Model       string
	// Status is the final HTTP status, 0 when no response was sent.
	Status int
	Tag    string

	Requests     int64
	CacheHits    int64
	InputTokens  int64
	OutputTokens int64
	CachedTokens int64
	CostNanoUSD  int64
	LatencyMsSum int64
	// LimitRejections counts requests the gateway's own rate, parallel or
	// budget limits refused.
	LimitRejections int64
	// LatencyBuckets holds non-cumulative counts, indexed by LatencyBucket.
	LatencyBuckets [10]int64
}

// Severity ranks a security finding.
type Severity string

// Finding severities.
const (
	SeverityLow    Severity = "low"
	SeverityMedium Severity = "medium"
	SeverityHigh   Severity = "high"
)

// FindingStatus is where a security finding stands.
type FindingStatus string

// Finding statuses. A resolved finding opens again when the problem returns; a
// dismissed one stays dismissed.
const (
	FindingOpen      FindingStatus = "open"
	FindingResolved  FindingStatus = "resolved"
	FindingDismissed FindingStatus = "dismissed"
)

// Valid reports whether s is a known finding status.
func (s FindingStatus) Valid() bool {
	switch s {
	case FindingOpen, FindingResolved, FindingDismissed:
		return true
	}
	return false
}

// SecurityFinding is one problem the security checks found. Detail holds the
// evidence and must never hold secrets or request/response bodies.
type SecurityFinding struct {
	ID    string
	OrgID string
	// DedupKey names the problem, unique within the org.
	DedupKey    string
	Kind        string
	Severity    Severity
	SubjectType string
	SubjectID   string
	Title       string
	Detail      json.RawMessage
	Status      FindingStatus
	FirstSeen   time.Time
	LastSeen    time.Time
	// AlertedAt is when it was sent to the alert channels; zero if not.
	AlertedAt time.Time
}

// HourlyUsage is one key's usage of one provider and model with one status in
// one clock hour.
type HourlyUsage struct {
	Hour        time.Time
	KeyID       string
	Provider    string
	Model       string
	Status      int
	Requests    int64
	CostNanoUSD int64
}

// AdvisoryFeed is the stored copy of one vulnerability advisory source.
type AdvisoryFeed struct {
	Source string
	// FetchedAt is when Advisories was downloaded; zero if never.
	FetchedAt time.Time
	// AttemptedAt is the last download try.
	AttemptedAt time.Time
	// ComponentsHash names the component set Advisories was cut down to.
	ComponentsHash string
	// Error says why the last try failed; "" when it worked.
	Error      string
	Advisories json.RawMessage
}

// ModelListing is the cached model list of one provider, or of the public
// retirement feed.
type ModelListing struct {
	// Source is a provider id, or the feed's name.
	Source string
	// Fingerprint names the destination the list was read from.
	Fingerprint string
	// FetchedAt is when Models was read; zero if never.
	FetchedAt   time.Time
	AttemptedAt time.Time
	// Unsupported marks a provider type without model discovery.
	Unsupported bool
	Error       string
	Models      json.RawMessage
}
