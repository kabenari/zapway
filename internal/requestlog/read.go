package requestlog

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrNotFound means the org has no unexpired row with that trace id.
	ErrNotFound = errors.New("requestlog: not found")
	// ErrBadCursor means a cursor List did not issue.
	ErrBadCursor = errors.New("requestlog: invalid cursor")
)

// Record is one logged request. RequestBody and ResponseBody are set by Get
// only.
type Record struct {
	Time                                   time.Time
	TraceID, Surface                       string
	KeyID, UserID, TeamID, Provider, Model string
	Stream                                 bool
	Status                                 int
	Outcome, ErrorKind                     string
	InputTokens, OutputTokens, CostNanoUSD int64
	Priced                                 bool
	LatencyMS, TTFBMS                      int64
	Attempts, Fallbacks                    int
	RouteReason                            string
	Tags                                   map[string]string
	RequestBody, ResponseBody              string
}

// Filter narrows List. Zero fields do not filter.
type Filter struct {
	TraceID, KeyID, Model, Outcome string
	From, To                       time.Time // From inclusive, To exclusive
	Cursor                         string
	Limit                          int // at most MaxLimit; 0 means DefaultLimit
}

// Page sizes of List.
const (
	DefaultLimit = 50
	MaxLimit     = 200
)

// Page is one page of List, newest first.
type Page struct {
	Records []Record
	Next    string // "" on the last page
}

// List returns the org's unexpired rows without their bodies.
func (s *Sink) List(ctx context.Context, orgID string, f Filter) (Page, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	from := s.cutoff()
	if f.From.After(from) {
		from = f.From
	}
	args := []any{orgID, from}
	where := []string{"org_id = $1", "ts >= $2"}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, cond+"$"+strconv.Itoa(len(args)))
	}
	for _, c := range []struct{ col, v string }{
		{"trace_id = ", f.TraceID}, {"key_id = ", f.KeyID}, {"model = ", f.Model}, {"outcome = ", f.Outcome},
	} {
		if c.v != "" {
			add(c.col, cleanText(c.v))
		}
	}
	if !f.To.IsZero() {
		add("ts < ", f.To)
	}
	if f.Cursor != "" {
		ts, id, err := parseCursor(f.Cursor)
		if err != nil {
			return Page{}, err
		}
		args = append(args, ts, id)
		where = append(where, fmt.Sprintf("(ts, trace_id) < ($%d, $%d)", len(args)-1, len(args)))
	}
	args = append(args, limit+1)
	// Only fixed column names and placeholders are concatenated.
	q := "SELECT " + columns + " FROM request_logs WHERE " + strings.Join(where, " AND ") + //nolint:gosec // G202: fixed column names and placeholders only
		" ORDER BY ts DESC, trace_id DESC LIMIT $" + strconv.Itoa(len(args))
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return Page{}, fmt.Errorf("requestlog: list: %w", safe(err))
	}
	defer func() { _ = rows.Close() }()
	var page Page
	for rows.Next() {
		var r Record
		if err := scan(rows.Scan, &r); err != nil {
			return Page{}, fmt.Errorf("requestlog: list: %w", safe(err))
		}
		page.Records = append(page.Records, r)
	}
	if err := rows.Err(); err != nil {
		return Page{}, fmt.Errorf("requestlog: list: %w", safe(err))
	}
	if len(page.Records) > limit {
		page.Records = page.Records[:limit]
		last := page.Records[limit-1]
		page.Next = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(last.Time.UnixMicro(), 10) + " " + last.TraceID))
	}
	return page, nil
}

// Get returns one unexpired row of the org with its bodies.
func (s *Sink) Get(ctx context.Context, orgID, traceID string) (Record, error) {
	q := "SELECT " + columns + ", request_body, response_body FROM request_logs" +
		" WHERE org_id = $1 AND trace_id = $2 AND ts >= $3 ORDER BY ts DESC LIMIT 1"
	var r Record
	row := s.db.QueryRowContext(ctx, q, orgID, cleanText(traceID), s.cutoff())
	err := scan(row.Scan, &r, &r.RequestBody, &r.ResponseBody)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("requestlog: get: %w", safe(err))
	}
	return r, nil
}

// scan reads the columns list, then extra.
func scan(f func(...any) error, r *Record, extra ...any) error {
	var org string
	var tags []byte
	dst := append([]any{&r.Time, &org, &r.TraceID, &r.Surface, &r.KeyID, &r.UserID, &r.TeamID, &r.Provider, &r.Model, &r.Stream,
		&r.Status, &r.Outcome, &r.ErrorKind, &r.InputTokens, &r.OutputTokens, &r.CostNanoUSD, &r.Priced, &r.LatencyMS, &r.TTFBMS,
		&r.Attempts, &r.Fallbacks, &tags, &r.RouteReason}, extra...)
	if err := f(dst...); err != nil {
		return err
	}
	r.Time = r.Time.UTC()
	return json.Unmarshal(tags, &r.Tags)
}

func parseCursor(c string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, "", ErrBadCursor
	}
	ts, id, ok := strings.Cut(string(b), " ")
	n, err := strconv.ParseInt(ts, 10, 64)
	if !ok || err != nil || id == "" || cleanText(id) != id {
		return time.Time{}, "", ErrBadCursor
	}
	return time.UnixMicro(n).UTC(), id, nil
}
