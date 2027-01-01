package dataplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/pkg/gwerr"
)

// apiError is a client-facing error. It renders in the wire shape of the API
// surface the request arrived on (see bodyFor).
type apiError struct {
	Status     int
	Type       string // on the Anthropic surface this is the wire type
	Code       string // unused on the Anthropic surface
	Message    string
	RetryAfter time.Duration
	// Header holds extra response headers, such as x-gw-budget-exhausted. It
	// is nil for most errors.
	Header map[string]string
	// limit marks a refusal by the gateway's own rate, parallel or budget
	// limits, for the usage counter.
	limit bool
}

// Error codes and types used on the OpenAI surface.
const (
	typeInvalidRequest = "invalid_request_error"
	typeAuth           = "authentication_error"
	typeAPI            = "api_error"
	typeRateLimit      = "rate_limit_error"
	typePermission     = "permission_error"
)

// errorBody is the OpenAI wire shape: {"error":{message,type,param,code}}.
type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Message string  `json:"message"`
	Type    string  `json:"type"`
	Param   *string `json:"param"`
	Code    string  `json:"code"`
}

func (e apiError) body() []byte {
	b, _ := json.Marshal(errorBody{Error: errorDetail{Message: e.Message, Type: e.Type, Code: e.Code}})
	return b
}

// anthropicBody is the Anthropic wire shape: {"type":"error","error":{type,message}}.
type anthropicBody struct {
	Type  string          `json:"type"`
	Error anthropicDetail `json:"error"`
}

type anthropicDetail struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// bodyFor renders e in the wire shape of surface. OpenAI chat completions and
// Responses share one envelope; Anthropic Messages has its own.
func (e apiError) bodyFor(surface canonical.Surface) []byte {
	if surface == canonical.SurfaceMessages {
		typ := e.Type
		switch e.Status {
		case http.StatusNotFound:
			typ = "not_found_error"
		case http.StatusRequestEntityTooLarge:
			typ = "request_too_large"
		case http.StatusGatewayTimeout:
			typ = "timeout_error"
		}
		b, _ := json.Marshal(anthropicBody{Type: "error", Error: anthropicDetail{Type: typ, Message: e.Message}})
		return b
	}
	return e.body()
}

// writeError writes e as OpenAI error JSON. Call it only before any response
// byte has been written.
func writeError(w http.ResponseWriter, e apiError) {
	writeErrorFor(w, canonical.SurfaceChatCompletions, e)
}

// writeErrorFor writes e in the error shape of surface. Call it only before
// any response byte has been written.
func writeErrorFor(w http.ResponseWriter, surface canonical.Surface, e apiError) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	if e.RetryAfter > 0 {
		h.Set("Retry-After", strconv.FormatInt(int64((e.RetryAfter+time.Second-1)/time.Second), 10))
	}
	for k, v := range e.Header {
		h.Set(k, v)
	}
	w.WriteHeader(e.Status)
	_, _ = w.Write(e.bodyFor(surface))
}

// scopeNoun names a budget scope ("key", "team" or "org", the values of
// store.ScopeType) for a message. It never names the scope's id. The data plane
// must not import the store, so the scope is matched as text.
func scopeNoun(scope string) string {
	switch scope {
	case "key":
		return "API key"
	case "team":
		return "team"
	}
	return "organization"
}

// quotaError maps a policy.Admit failure to the surface's native quota error.
// The messages name the limit kind, scope and period, never an amount, a key
// name or another tenant's data. An error that is not a *policy.QuotaError
// maps to a generic 500.
func quotaError(surface canonical.Surface, err error) apiError {
	switch {
	case errors.Is(err, policy.ErrUnpriced):
		return apiError{Status: http.StatusForbidden, Type: typePermission, Code: "model_unpriced",
			Message: "A budget applies and the model has no price, so the request cannot be admitted."}
	case errors.Is(err, policy.ErrLimitOutOfRange):
		return errInvalidRequest("'n' or the output token limit is out of range.")
	}
	var qe *policy.QuotaError
	if !errors.As(err, &qe) {
		return apiError{Status: http.StatusInternalServerError, Type: typeAPI, Code: "admission_error", Message: "The request could not be admitted."}
	}
	anthropic := surface == canonical.SurfaceMessages
	e := apiError{Status: http.StatusTooManyRequests, limit: true}
	switch qe.Kind {
	case policy.QuotaParallel:
		e.RetryAfter = qe.RetryAfter
		e.Type, e.Code = "requests", "rate_limit_exceeded"
		e.Message = "Too many requests in flight for this API key."
	case policy.QuotaRPM, policy.QuotaTPM:
		e.RetryAfter = qe.RetryAfter
		e.Code = "rate_limit_exceeded"
		what := "requests"
		if qe.Kind == policy.QuotaTPM {
			what = "tokens"
		}
		e.Type = what
		e.Message = fmt.Sprintf("Rate limit reached: %s per minute exceeded for this API key. Retry after %d seconds.", what, int64((qe.RetryAfter+time.Second-1)/time.Second))
	default:
		e.Type, e.Code = "insufficient_quota", "insufficient_quota"
		e.Header = map[string]string{headerBudgetExhausted: string(qe.Scope)}
		e.Message = fmt.Sprintf("The %s budget for this %s is exhausted.", qe.Period, scopeNoun(string(qe.Scope)))
		if qe.Scope == "shared" {
			e.Message = fmt.Sprintf("A %s shared budget used by this API key is exhausted.", qe.Period)
		}
		if qe.Strict {
			e.Message = fmt.Sprintf("The remaining %s budget for this %s allows only %d output tokens; the minimum is %d.", qe.Period, scopeNoun(string(qe.Scope)), qe.MaxOutput, policy.StrictMinOutput)
		}
	}
	if anthropic {
		e.Type, e.Code = typeRateLimit, ""
		if e.Header[headerBudgetExhausted] != "" {
			e.Header["x-should-retry"] = "false" // retrying cannot refill a budget
		}
	}
	return e
}

func errInvalidRequest(msg string) apiError {
	return apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "invalid_request", Message: msg}
}

var errKeyLimitsMissing = apiError{
	Status: http.StatusForbidden, Type: typePermission, Code: "key_limits_missing",
	Message: "This API key has no complete limits. An administrator must set its allowed models, rate limits and budget.",
}

var errUnauthorized = apiError{
	Status: http.StatusUnauthorized, Type: typeAuth, Code: "invalid_api_key", Message: "Incorrect API key provided.",
}

// upstreamError maps a provider failure to a client error. It classifies with
// gwerr.KindOf and errors.As, never by message text. timedOut says the
// gateway's own request deadline fired.
func upstreamError(err error, timedOut bool) apiError {
	var pe *policy.ProviderLimitError
	if errors.As(err, &pe) {
		return providerLimitError(pe)
	}
	if timedOut || errors.Is(err, context.DeadlineExceeded) {
		return apiError{Status: http.StatusGatewayTimeout, Type: typeAPI, Code: "upstream_timeout", Message: "The upstream provider did not respond in time."}
	}
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge == nil {
		return apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "upstream_error", Message: "The upstream provider returned an error."}
	}
	switch ge.Kind {
	case gwerr.KindAuth:
		// Never 401: that would tell a caller with a valid virtual key that
		// its own key is bad.
		return apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "upstream_auth_error", Message: "The gateway could not authenticate with the upstream provider."}
	case gwerr.KindQuota:
		return apiError{Status: http.StatusTooManyRequests, Type: typeRateLimit, Code: "upstream_rate_limited", Message: "The upstream provider rate-limited the request.", RetryAfter: ge.RetryAfter}
	case gwerr.KindRetryable:
		return apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "upstream_unavailable", Message: "The upstream provider is unavailable."}
	case gwerr.KindBadRequest:
		// The one kind that forwards upstream text: it describes the caller's
		// own request. gwerr truncates it to MaxMessageLen.
		msg := ge.Message
		if msg == "" {
			msg = "The upstream provider rejected the request."
		}
		return apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "upstream_bad_request", Message: msg}
	default:
		return apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "upstream_error", Message: "The upstream provider returned an error."}
	}
}

// errorKind is the value recorded on the usage event for err.
func errorKind(err error) string {
	if err == nil {
		return ""
	}
	return string(gwerr.KindOf(err))
}
