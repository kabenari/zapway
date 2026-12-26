package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// Error codes returned in {"error":{"code":...}}.
const (
	codeInvalidRequest        = "invalid_request"
	codeUnknownProviderType   = "unknown_provider_type"
	codeInvalidProviderCfg    = "invalid_provider_config"
	codeInvalidReference      = "invalid_reference"
	codeUnauthorized          = "unauthorized"
	codeLoginFailed           = "invalid_credentials"
	codeForbidden             = "forbidden"
	codeNotFound              = "not_found"
	codeMethodNotAllowed      = "method_not_allowed"
	codeConflict              = "conflict"
	codeInUse                 = "in_use"
	codeCredentialsRequired   = "credentials_required"
	codeMasterKeyMissing      = "master_key_not_configured"
	codePayloadTooLarge       = "payload_too_large"
	codeUnsupportedMediaType  = "unsupported_media_type"
	codeRateLimited           = "rate_limited"
	codeProviderRequestFailed = "provider_request_failed"
	codeInternal              = "internal_error"
)

// apiError is an error with an HTTP status and a stable code. Message is
// static or built from validated field names: it never echoes secrets, SQL or
// driver text. Err is the real cause, for the log only.
type apiError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
	Err        error
}

func (e apiError) Error() string { return e.Code + ": " + e.Message }
func (e apiError) Unwrap() error { return e.Err }

func badRequest(msg string) apiError {
	return apiError{Status: http.StatusBadRequest, Code: codeInvalidRequest, Message: msg}
}

func notFound() apiError {
	return apiError{Status: http.StatusNotFound, Code: codeNotFound, Message: "resource not found"}
}

func unauthorized() apiError {
	return apiError{Status: http.StatusUnauthorized, Code: codeUnauthorized, Message: "authentication required"}
}

func forbidden(msg string) apiError {
	return apiError{Status: http.StatusForbidden, Code: codeForbidden, Message: msg}
}

func invalidReference(msg string) apiError {
	return apiError{Status: http.StatusBadRequest, Code: codeInvalidReference, Message: msg}
}

// op says what a store call was doing, so ErrReference can be mapped.
type op int

const (
	opRead op = iota
	opWrite
	opDelete
)

// mapStoreError maps store sentinels to API errors with errors.Is. Anything
// else becomes a generic 500 that keeps err for the log.
func mapStoreError(o op, err error) apiError {
	switch {
	case errors.Is(err, store.ErrNotFound):
		e := notFound()
		e.Err = err
		return e
	case errors.Is(err, store.ErrConflict):
		return apiError{Status: http.StatusConflict, Code: codeConflict, Message: "a resource with the same unique name already exists", Err: err}
	case errors.Is(err, store.ErrInvalid):
		return apiError{Status: http.StatusBadRequest, Code: codeInvalidRequest, Message: "the request failed validation", Err: err}
	case errors.Is(err, store.ErrReference):
		if o == opDelete {
			return apiError{Status: http.StatusConflict, Code: codeInUse, Message: "the resource is still referenced by another resource", Err: err}
		}
		return apiError{Status: http.StatusBadRequest, Code: codeInvalidReference, Message: "a referenced resource does not exist", Err: err}
	}
	return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
}

// asAPIError turns any error into an apiError.
func asAPIError(err error) apiError {
	var ae apiError
	if errors.As(err, &ae) {
		return ae
	}
	return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeError(w http.ResponseWriter, e apiError) {
	if e.RetryAfter > 0 {
		secs := int(e.RetryAfter.Seconds())
		if time.Duration(secs)*time.Second < e.RetryAfter {
			secs++
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
	writeJSON(w, e.Status, errorBody{Error: errorDetail{Code: e.Code, Message: e.Message}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"internal_error","message":"internal error"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}
