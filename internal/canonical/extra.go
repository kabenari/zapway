package canonical

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
)

// Extra holds JSON fields the canonical types do not model. It is how provider
// passthrough "extra" survives a decode/encode cycle.
type Extra map[string]json.RawMessage

// jsonFieldNames returns the lower-cased JSON names of t's struct fields, read
// from the struct tags so the "known" set cannot drift from the types. The
// result is read-only after package initialisation.
func jsonFieldNames(t reflect.Type) map[string]struct{} {
	names := make(map[string]struct{}, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		names[strings.ToLower(name)] = struct{}{}
	}
	return names
}

// decodeInto decodes data into plain (a pointer to a method-less alias type)
// and returns every top-level key that known does not list. A JSON null is a
// no-op.
func decodeInto(data []byte, plain any, known map[string]struct{}) (Extra, error) {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil, nil
	}
	if err := json.Unmarshal(data, plain); err != nil {
		return nil, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	var extra Extra
	for k, v := range all {
		if _, ok := known[strings.ToLower(k)]; ok {
			continue
		}
		if extra == nil {
			extra = Extra{}
		}
		extra[k] = v
	}
	return extra, nil
}

// encodeFrom marshals plain (a method-less alias value) and adds the keys of
// extra that the typed fields did not produce. Typed fields win on conflict.
// Key order is sorted, so output is deterministic.
func encodeFrom(plain any, extra Extra) ([]byte, error) {
	b, err := json.Marshal(plain)
	if err != nil || len(extra) == 0 {
		return b, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for k, v := range extra {
		if _, ok := m[k]; !ok {
			m[k] = v
		}
	}
	return json.Marshal(m)
}
