package admin

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/zapway/zapway/internal/requestlog"
)

// LogReader reads the request log. *requestlog.Sink implements it.
type LogReader interface {
	List(ctx context.Context, orgID string, f requestlog.Filter) (requestlog.Page, error)
	Get(ctx context.Context, orgID, traceID string) (requestlog.Record, error)
}

// logDTO is one logged request without its bodies.
type logDTO struct {
	TraceID      string            `json:"trace_id"`
	Time         time.Time         `json:"time"`
	Surface      string            `json:"surface"`
	KeyID        string            `json:"key_id"`
	UserID       string            `json:"user_id"`
	TeamID       string            `json:"team_id"`
	Provider     string            `json:"provider"`
	Model        string            `json:"model"`
	Stream       bool              `json:"stream"`
	Status       int               `json:"status"`
	Outcome      string            `json:"outcome"`
	ErrorKind    string            `json:"error_kind"`
	InputTokens  int64             `json:"input_tokens"`
	OutputTokens int64             `json:"output_tokens"`
	CostUSD      *float64          `json:"cost_usd"`
	LatencyMS    int64             `json:"latency_ms"`
	TTFBMS       int64             `json:"ttfb_ms"`
	Attempts     int               `json:"attempts"`
	Fallbacks    int               `json:"fallbacks"`
	RouteReason  string            `json:"route_reason"`
	Tags         map[string]string `json:"tags"`
}

type logDetailDTO struct {
	logDTO
	Request  string `json:"request"`
	Response string `json:"response"`
}

type logListDTO struct {
	Data      []logDTO `json:"data"`
	NextAfter *string  `json:"next_after"`
	// SinkConfigured is false when this deployment has no request-log database.
	SinkConfigured bool `json:"sink_configured"`
}

func toLogDTO(r requestlog.Record) logDTO {
	d := logDTO{TraceID: r.TraceID, Time: r.Time, Surface: r.Surface, KeyID: r.KeyID, UserID: r.UserID, TeamID: r.TeamID,
		Provider: r.Provider, Model: r.Model, Stream: r.Stream, Status: r.Status, Outcome: r.Outcome, ErrorKind: r.ErrorKind,
		InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, LatencyMS: r.LatencyMS, TTFBMS: r.TTFBMS,
		Attempts: r.Attempts, Fallbacks: r.Fallbacks, Tags: r.Tags,
		RouteReason: r.RouteReason}
	if d.Tags == nil {
		d.Tags = map[string]string{}
	}
	if r.Priced {
		usd := float64(r.CostNanoUSD) / nanoPerUSD
		d.CostUSD = &usd
	}
	return d
}

// listLogs lists traced requests, newest first, without bodies. The route is
// admin only: see the plan of WI-29.
func (a *api) listLogs(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	f := requestlog.Filter{TraceID: q.Get("trace_id"), KeyID: q.Get("key_id"), Model: q.Get("model"),
		Outcome: q.Get("outcome"), Cursor: q.Get("after")}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > requestlog.MaxLimit {
			return badRequest("limit must be an integer from 1 to 200")
		}
		f.Limit = n
	}
	for _, p := range []struct {
		name string
		dst  *time.Time
	}{{"from", &f.From}, {"to", &f.To}} {
		if v := q.Get(p.name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return badRequest(p.name + " must be an RFC 3339 time")
			}
			*p.dst = t
		}
	}
	out := logListDTO{Data: []logDTO{}, SinkConfigured: a.logs != nil}
	if a.logs != nil {
		page, err := a.logs.List(r.Context(), principalFrom(r.Context()).User.OrgID, f)
		if errors.Is(err, requestlog.ErrBadCursor) {
			return badRequest("after is not a cursor this server issued")
		}
		if err != nil {
			return err
		}
		for _, rec := range page.Records {
			out.Data = append(out.Data, toLogDTO(rec))
		}
		if page.Next != "" {
			out.NextAfter = &page.Next
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// getLog returns one traced request with its bodies.
func (a *api) getLog(w http.ResponseWriter, r *http.Request) error {
	if a.logs == nil {
		return notFound()
	}
	u := principalFrom(r.Context()).User
	rec, err := a.logs.Get(r.Context(), u.OrgID, r.PathValue("trace_id"))
	if errors.Is(err, requestlog.ErrNotFound) {
		return notFound()
	}
	if err != nil {
		return err
	}
	// Who read which bodies. Ids only; the audit log is WI-39.
	a.log.Info("request log read", "user_id", u.ID, "logged_trace_id", rec.TraceID)
	writeJSON(w, http.StatusOK, logDetailDTO{logDTO: toLogDTO(rec), Request: rec.RequestBody, Response: rec.ResponseBody})
	return nil
}
