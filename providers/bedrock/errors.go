package bedrock

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/zapway/zapway/pkg/gwerr"
)

// unparseableMessage replaces the message when an error body cannot be read.
// The raw body is never copied into an error, because providers can echo
// prompt text.
const unparseableMessage = "unparseable upstream error body"

// exceptionKinds maps a Bedrock runtime exception type to a gwerr kind. A type
// missing here falls back to the HTTP status.
var exceptionKinds = map[string]gwerr.Kind{
	"ThrottlingException":            gwerr.KindQuota,
	"ServiceQuotaExceededException":  gwerr.KindQuota,
	"AccessDeniedException":          gwerr.KindAuth,
	"UnrecognizedClientException":    gwerr.KindAuth,
	"ExpiredTokenException":          gwerr.KindAuth,
	"InvalidSignatureException":      gwerr.KindAuth,
	"IncompleteSignature":            gwerr.KindAuth,
	"ValidationException":            gwerr.KindBadRequest,
	"ResourceNotFoundException":      gwerr.KindBadRequest,
	"ModelErrorException":            gwerr.KindBadRequest,
	"ModelTimeoutException":          gwerr.KindRetryable,
	"ModelNotReadyException":         gwerr.KindRetryable,
	"ServiceUnavailableException":    gwerr.KindRetryable,
	"InternalServerException":        gwerr.KindRetryable,
	"ModelStreamErrorException":      gwerr.KindRetryable,
	"InternalFailure":                gwerr.KindRetryable,
	"ThrottledException":             gwerr.KindQuota,
	"RequestLimitExceeded":           gwerr.KindQuota,
	"TooManyRequestsException":       gwerr.KindQuota,
	"UnknownOperationException":      gwerr.KindBadRequest,
	"SerializationException":         gwerr.KindBadRequest,
	"RequestEntityTooLargeException": gwerr.KindBadRequest,
}

// exceptionType normalises an error type: it strips a ":http://..." suffix and
// a "namespace#" prefix.
func exceptionType(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndexByte(s, '#'); i >= 0 {
		s = s[i+1:]
	}
	return s
}

// parseErrorBody reads the JSON error body: {"message": "..."} plus an optional
// "__type" or "code".
func parseErrorBody(body []byte) (typ, msg string, ok bool) {
	var e struct {
		Type     string `json:"__type"`
		Code     string `json:"code"`
		Message  string `json:"message"`
		MessageC string `json:"Message"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return "", "", false
	}
	typ = e.Type
	if typ == "" {
		typ = e.Code
	}
	msg = e.Message
	if msg == "" {
		msg = e.MessageC
	}
	return exceptionType(typ), msg, true
}

// mapError normalises a non-2xx reply. The exception type (header
// x-amzn-errortype, else the body) decides the kind, and the status fills in
// when the type is unknown. Retry-After is honoured.
//
// A 2xx reply whose body starts with an eventstream exception frame (the first
// frame of a stream) has no status to go by, so it is classified like an
// in-stream exception.
func mapError(resp *http.Response, body []byte) *gwerr.Error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if fr, err := newFrameReader(io.NopCloser(bytes.NewReader(body))).next(); err == nil && fr.kind != frameEvent {
			return exceptionError(fr.typ, fr.payload)
		}
	}
	typ := exceptionType(resp.Header.Get("x-amzn-errortype"))
	bodyTyp, msg, ok := parseErrorBody(body)
	if typ == "" {
		typ = bodyTyp
	}
	if !ok {
		msg = unparseableMessage
	}
	e := gwerr.FromStatus(resp.StatusCode, resp.Header, typ, msg)
	if k, known := exceptionKinds[typ]; known {
		e.Kind = k
	}
	return e
}

// exceptionError classifies an exception frame in an eventstream. Such a frame
// has no HTTP status, so the exception type decides the kind.
func exceptionError(typ string, payload []byte) *gwerr.Error {
	typ = exceptionType(typ)
	// The eventstream header names exceptions in lowerCamel
	// ("throttlingException"); the table and the HTTP header use UpperCamel.
	if typ != "" {
		typ = strings.ToUpper(typ[:1]) + typ[1:]
	}
	_, msg, ok := parseErrorBody(payload)
	if !ok {
		msg = unparseableMessage
	}
	k, known := exceptionKinds[typ]
	if !known {
		k = gwerr.KindUpstream
	}
	return gwerr.New(k, 0, typ, msg)
}
