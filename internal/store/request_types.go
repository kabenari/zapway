package store

import (
	"context"
	"time"
)

// PrefixRequestLabel starts the id of a request label.
const PrefixRequestLabel = "rqlb"

// Request label states.
const (
	LabelLabelled = "labelled"
	LabelPrivate  = "private"
	LabelFailed   = "failed"
)

// RequestAnswer is one answer a decision model may give, and what it means.
type RequestAnswer struct {
	Value       string `json:"value"`
	Description string `json:"description"`
}

// RequestAnswers are the answers to the two questions asked of a request.
type RequestAnswers struct {
	Difficulty []RequestAnswer `json:"difficulty"` // easiest first
	Kinds      []RequestAnswer `json:"kinds"`
}

// RequestTypeSettings are an org's request type labelling (WI-87). Model and
// Backup are "provider/model"; Compare maps a difficulty to a cheaper model.
type RequestTypeSettings struct {
	OrgID           string
	Enabled         bool
	Model, Backup   string
	PayKeyID        string
	Share           int // percent of requests, 1 to 100
	KeyIDs          []string
	PolicyIDs       []string
	DailyCapNanoUSD int64
	Answers         RequestAnswers
	Compare         map[string]string
	UpdatedAt       time.Time
}

// RequestLabel is what one request was labelled as. It holds no text.
type RequestLabel struct {
	ID, OrgID                     string
	CreatedAt                     time.Time
	KeyID, TeamID                 string
	ServiceAccountID              string
	Provider, Model               string // what served the request
	Status                        string
	Difficulty                    string
	DifficultyConfidence          float64
	Kind                          string
	KindConfidence                float64
	InputTokens, OutputTokens     int64
	CostNanoUSD                   int64
	LabelModel                    string
	LabelCostNanoUSD, LabelMillis int64
}

// RequestTypes stores request type labelling. The request path never calls it.
type RequestTypes interface {
	// PutRequestTypeSettings saves an org's settings and signals a change.
	PutRequestTypeSettings(ctx context.Context, s RequestTypeSettings) (RequestTypeSettings, error)
	GetRequestTypeSettings(ctx context.Context, orgID string) (RequestTypeSettings, error)
	ListRequestTypeSettings(ctx context.Context) ([]RequestTypeSettings, error)

	AddRequestLabel(ctx context.Context, l RequestLabel) error
	// ListRequestLabels returns up to limit of an org's labels created before
	// until, oldest first, after the label (afterAt, afterID).
	ListRequestLabels(ctx context.Context, orgID string, afterAt time.Time, afterID string, until time.Time, limit int) ([]RequestLabel, error)
	// PruneRequestTypes removes labels and spend days older than before.
	PruneRequestTypes(ctx context.Context, before time.Time) (int64, error)

	// ReserveRequestTypeSpend adds nano to the org's spend of day (YYYY-MM-DD,
	// UTC) if it stays within capNano, in one conditional update.
	ReserveRequestTypeSpend(ctx context.Context, orgID, day string, nano, capNano int64) (bool, error)
	// SettleRequestTypeSpend corrects a reservation by delta.
	SettleRequestTypeSpend(ctx context.Context, orgID, day string, delta int64) error
	GetRequestTypeSpend(ctx context.Context, orgID, day string) (int64, error)
}
