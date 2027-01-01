package tools

// A small JSON Schema checker for tool input. It knows the keywords tools use
// and refuses a schema with any other, so nothing is ever silently unchecked.
// An object that names its properties takes no others unless it says so.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"unicode/utf8"
)

const (
	maxSchema      = 16 << 10
	maxSchemaDepth = 12
)

// ErrSchema marks a schema the gateway cannot check input against.
var ErrSchema = errors.New("unsupported input schema")

// ErrInput marks input that does not fit its schema; the text says where.
var ErrInput = errors.New("invalid tool input")

// notes are keywords that describe and do not constrain.
var notes = map[string]bool{"$schema": true, "$id": true, "$comment": true, "title": true, "description": true,
	"default": true, "examples": true, "format": true, "deprecated": true, "readOnly": true, "writeOnly": true}

// Schema is a compiled input schema.
type Schema struct {
	types                  []string
	props                  map[string]*Schema
	required               []string
	extra                  *Schema // additionalProperties as a schema
	extraAllowed           bool
	items                  *Schema
	enum                   []any
	min, max, above, below *float64
	minLen, maxLen         *int
	minItems, maxItems     *int
	pattern                *regexp.Regexp
	anyOf, oneOf, allOf    []*Schema
}

// Compile reads an input schema: a JSON object that describes an object.
func Compile(raw []byte) (*Schema, error) {
	if len(raw) > maxSchema {
		return nil, fmt.Errorf("%w: longer than 16 KiB", ErrSchema)
	}
	v, err := decode(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: not JSON", ErrSchema)
	}
	s, err := compile(v, 0)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(s.types, []string{"object"}) {
		return nil, fmt.Errorf(`%w: the top level must have "type": "object"`, ErrSchema)
	}
	return s, nil
}

func decode(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.More() {
		return nil, errors.New("trailing data")
	}
	return v, nil
}

func compile(v any, depth int) (*Schema, error) {
	bad := func(what string) (*Schema, error) { return nil, fmt.Errorf("%w: %s", ErrSchema, what) }
	m, ok := v.(map[string]any)
	if !ok || depth > maxSchemaDepth {
		return bad("every schema must be an object, at most 12 deep")
	}
	s := &Schema{}
	var extraSaid bool
	for k, x := range m {
		var err error
		switch k {
		case "type":
			switch t := x.(type) {
			case string:
				s.types = []string{t}
			case []any:
				for _, e := range t {
					str, _ := e.(string)
					s.types = append(s.types, str)
				}
			}
			for _, t := range s.types {
				if !slices.Contains([]string{"object", "array", "string", "number", "integer", "boolean", "null"}, t) {
					return bad("unknown type")
				}
			}
			if len(s.types) == 0 {
				return bad("type must be a string or a list of strings")
			}
		case "properties":
			props, ok := x.(map[string]any)
			if !ok {
				return bad("properties must be an object")
			}
			s.props = map[string]*Schema{}
			for name, p := range props {
				if s.props[name], err = compile(p, depth+1); err != nil {
					return nil, err
				}
			}
		case "required":
			list, ok := x.([]any)
			if !ok {
				return bad("required must be a list")
			}
			for _, e := range list {
				str, ok := e.(string)
				if !ok {
					return bad("required must list names")
				}
				s.required = append(s.required, str)
			}
		case "additionalProperties":
			extraSaid = true
			if b, ok := x.(bool); ok {
				s.extraAllowed = b
				continue
			}
			if s.extra, err = compile(x, depth+1); err != nil {
				return nil, err
			}
			s.extraAllowed = true
		case "items":
			if s.items, err = compile(x, depth+1); err != nil {
				return nil, err
			}
		case "enum":
			list, ok := x.([]any)
			if !ok || len(list) == 0 {
				return bad("enum must be a non-empty list")
			}
			s.enum = list
		case "const":
			s.enum = []any{x}
		case "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum":
			n, ok := number(x)
			if !ok {
				return bad(k + " must be a number")
			}
			switch k {
			case "minimum":
				s.min = &n
			case "maximum":
				s.max = &n
			case "exclusiveMinimum":
				s.above = &n
			default:
				s.below = &n
			}
		case "minLength", "maxLength", "minItems", "maxItems":
			f, ok := number(x)
			if !ok || f < 0 || f != math.Trunc(f) || f > 1<<30 {
				return bad(k + " must be a whole number")
			}
			n := int(f)
			switch k {
			case "minLength":
				s.minLen = &n
			case "maxLength":
				s.maxLen = &n
			case "minItems":
				s.minItems = &n
			default:
				s.maxItems = &n
			}
		case "pattern":
			str, ok := x.(string)
			if !ok {
				return bad("pattern must be a string")
			}
			if s.pattern, err = regexp.Compile(str); err != nil {
				return bad("pattern is not a regular expression the gateway can run")
			}
		case "anyOf", "oneOf", "allOf":
			list, ok := x.([]any)
			if !ok || len(list) == 0 {
				return bad(k + " must be a non-empty list")
			}
			subs := make([]*Schema, len(list))
			for i, e := range list {
				if subs[i], err = compile(e, depth+1); err != nil {
					return nil, err
				}
			}
			switch k {
			case "anyOf":
				s.anyOf = subs
			case "oneOf":
				s.oneOf = subs
			default:
				s.allOf = subs
			}
		default:
			if !notes[k] {
				return bad("the keyword " + strconv.Quote(k) + " is not supported")
			}
		}
	}
	if !extraSaid {
		s.extraAllowed = s.props == nil
	}
	return s, nil
}

func number(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil
}

// Check validates one JSON document.
func (s *Schema) Check(raw []byte) error {
	v, err := decode(raw)
	if err != nil {
		return fmt.Errorf("%w: the arguments are not JSON", ErrInput)
	}
	return s.check(v, "input")
}

func typeOf(v any) []string {
	switch x := v.(type) {
	case nil:
		return []string{"null"}
	case bool:
		return []string{"boolean"}
	case string:
		return []string{"string"}
	case json.Number:
		if f, err := x.Float64(); err == nil && f == math.Trunc(f) {
			return []string{"integer", "number"}
		}
		return []string{"number"}
	case []any:
		return []string{"array"}
	}
	return []string{"object"}
}

func (s *Schema) check(v any, at string) error {
	fail := func(why string) error { return fmt.Errorf("%w: %s %s", ErrInput, at, why) }
	if s.types != nil && !slices.ContainsFunc(typeOf(v), func(t string) bool { return slices.Contains(s.types, t) }) {
		return fail("has the wrong type")
	}
	if s.enum != nil && !slices.ContainsFunc(s.enum, func(e any) bool { return reflect.DeepEqual(e, v) }) {
		return fail("is not one of the allowed values")
	}
	switch x := v.(type) {
	case string:
		n := utf8.RuneCountInString(x)
		if (s.minLen != nil && n < *s.minLen) || (s.maxLen != nil && n > *s.maxLen) {
			return fail("has the wrong length")
		}
		if s.pattern != nil && !s.pattern.MatchString(x) {
			return fail("does not match the pattern")
		}
	case json.Number:
		f, err := x.Float64()
		if err != nil || (s.min != nil && f < *s.min) || (s.max != nil && f > *s.max) ||
			(s.above != nil && f <= *s.above) || (s.below != nil && f >= *s.below) {
			return fail("is out of range")
		}
	case []any:
		if (s.minItems != nil && len(x) < *s.minItems) || (s.maxItems != nil && len(x) > *s.maxItems) {
			return fail("has the wrong number of items")
		}
		if s.items != nil {
			for i, e := range x {
				if err := s.items.check(e, at+"["+strconv.Itoa(i)+"]"); err != nil {
					return err
				}
			}
		}
	case map[string]any:
		for _, r := range s.required {
			if _, ok := x[r]; !ok {
				return fail("lacks " + strconv.Quote(r))
			}
		}
		for name, e := range x {
			p := s.props[name]
			switch {
			case p != nil:
			case !s.extraAllowed:
				return fail("has a field that is not in the schema")
			default:
				p = s.extra
			}
			if p != nil {
				if err := p.check(e, at+"."+name); err != nil {
					return err
				}
			}
		}
	}
	for _, sub := range s.allOf {
		if err := sub.check(v, at); err != nil {
			return err
		}
	}
	matches := func(list []*Schema) (n int) {
		for _, sub := range list {
			if sub.check(v, at) == nil {
				n++
			}
		}
		return n
	}
	if s.anyOf != nil && matches(s.anyOf) == 0 {
		return fail("matches none of the allowed shapes")
	}
	if s.oneOf != nil && matches(s.oneOf) != 1 {
		return fail("must match exactly one of the allowed shapes")
	}
	return nil
}
