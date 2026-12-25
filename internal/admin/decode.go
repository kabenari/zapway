package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"unicode"
)

const (
	defaultMaxBodyBytes = 1 << 20
	defaultPageLimit    = 100
	maxPageLimit        = 1000
)

// decodeJSON reads one JSON object from the request body into dst. It
// enforces Content-Type, the size limit, unknown fields and trailing data.
func decodeJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return apiError{Status: http.StatusUnsupportedMediaType, Code: codeUnsupportedMediaType, Message: "Content-Type must be application/json"}
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return decodeError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return decodeError(err)
		}
		return badRequest("request body must contain a single JSON object")
	}
	return nil
}

func decodeError(err error) error {
	var (
		mbe *http.MaxBytesError
		ute *json.UnmarshalTypeError
		se  *json.SyntaxError
	)
	switch {
	case errors.As(err, &mbe):
		return apiError{Status: http.StatusRequestEntityTooLarge, Code: codePayloadTooLarge, Message: "request body is too large"}
	case errors.Is(err, io.EOF):
		return badRequest("request body is empty")
	case errors.As(err, &ute):
		if ute.Field != "" {
			return badRequest("field " + strconv.Quote(ute.Field) + " has the wrong type")
		}
		return badRequest("request body has the wrong type")
	case errors.As(err, &se), errors.Is(err, io.ErrUnexpectedEOF):
		return badRequest("request body is not valid JSON")
	}
	return badRequest("request body has an unknown or invalid field")
}

// nullable distinguishes an absent JSON key (Set false) from an explicit null
// (Set true, Value nil) in PATCH bodies.
type nullable[T any] struct {
	Set   bool
	Value *T
}

// UnmarshalJSON implements json.Unmarshaler.
func (n *nullable[T]) UnmarshalJSON(b []byte) error {
	n.Set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		n.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n.Value = &v
	return nil
}

// listResponse is the envelope of every list endpoint.
type listResponse[T any] struct {
	Data      []T     `json:"data"`
	NextAfter *string `json:"next_after"`
}

// pageParams reads limit and after from the query string.
func pageParams(q url.Values) (limit int, after string, err error) {
	limit = defaultPageLimit
	if v := q.Get("limit"); v != "" {
		limit, err = strconv.Atoi(v)
		if err != nil || limit < 1 || limit > maxPageLimit {
			return 0, "", badRequest("limit must be an integer from 1 to " + strconv.Itoa(maxPageLimit))
		}
	}
	return limit, q.Get("after"), nil
}

// paginate slices items (already in store order) after the item with id after.
func paginate[T any](items []T, id func(T) string, q url.Values, conv func(T) any) (listResponse[any], error) {
	limit, after, err := pageParams(q)
	if err != nil {
		return listResponse[any]{}, err
	}
	start := 0
	if after != "" {
		start = -1
		for i, it := range items {
			if id(it) == after {
				start = i + 1
				break
			}
		}
		if start < 0 {
			return listResponse[any]{}, badRequest("after does not match any item")
		}
	}
	end := min(start+limit, len(items))
	out := listResponse[any]{Data: make([]any, 0, end-start)}
	for _, it := range items[start:end] {
		out.Data = append(out.Data, conv(it))
	}
	if end < len(items) && end > start {
		last := id(items[end-1])
		out.NextAfter = &last
	}
	return out, nil
}

// validName reports whether s is 1..max runes with no whitespace or control
// characters.
func validName(s string, maxLen int) bool {
	n := 0
	for _, r := range s {
		n++
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return n >= 1 && n <= maxLen
}

// validLabel reports whether s is at most max runes with no control characters.
func validLabel(s string, maxLen int) bool {
	n := 0
	for _, r := range s {
		n++
		if unicode.IsControl(r) {
			return false
		}
	}
	return n <= maxLen
}
