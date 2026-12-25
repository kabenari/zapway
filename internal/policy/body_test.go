package policy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestParseEmptyAndNull(t *testing.T) {
	for name, raw := range map[string]string{"empty": "", "null": "null", "whitespace": "  \n\t ", "empty object": "{}"} {
		t.Run(name, func(t *testing.T) {
			b, err := Parse(json.RawMessage(raw))
			if err != nil {
				t.Fatalf("Parse(%q): %v", raw, err)
			}
			if b.Allow != nil || b.Deny != nil || b.RequiredMetadata != nil {
				t.Errorf("Parse(%q) = %+v, want zero Body", raw, b)
			}
		})
	}
}

func TestParseAllowPresence(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantNil bool
	}{
		{"empty list is non-nil", `{"allow":[]}`, false},
		{"absent is nil", `{"deny":["a/b"]}`, true},
		{"null is nil", `{"allow":null}`, true},
		{"populated is non-nil", `{"allow":["a/b"]}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, err := Parse(json.RawMessage(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if (b.Allow == nil) != tc.wantNil {
				t.Errorf("Allow = %#v, want nil=%v", b.Allow, tc.wantNil)
			}
		})
	}
}

func TestParseIgnoresUnknownFields(t *testing.T) {
	b, err := Parse(json.RawMessage(`{"rate_limits":{},"zero_retention":true,"allow":["a/b"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Allow) != 1 || b.Allow[0] != "a/b" {
		t.Errorf("Allow = %v, want [a/b]", b.Allow)
	}
}

func TestParseReadsAllThreeFields(t *testing.T) {
	b, err := Parse(json.RawMessage(`{"allow":["x/*"],"deny":["x/y"],"required_metadata":["env"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Allow) != 1 || len(b.Deny) != 1 || len(b.RequiredMetadata) != 1 {
		t.Errorf("Body = %+v", b)
	}
}

func TestParseRejectsBadShapes(t *testing.T) {
	tests := []struct{ name, raw string }{
		{"array root", `[]`},
		{"string root", `"x"`},
		{"number root", `7`},
		{"truncated object", `{"allow":`},
		{"allow is string", `{"allow":"x"}`},
		{"deny has number", `{"deny":[1]}`},
		{"required_metadata is object", `{"required_metadata":{}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(json.RawMessage(tc.raw))
			if !errors.Is(err, ErrInvalidBody) {
				t.Fatalf("Parse(%s) error = %v, want ErrInvalidBody", tc.raw, err)
			}
			if err := Validate(json.RawMessage(tc.raw)); !errors.Is(err, ErrInvalidBody) {
				t.Errorf("Validate(%s) = %v, want ErrInvalidBody", tc.raw, err)
			}
		})
	}
}

func TestParseRejectsBadEntries(t *testing.T) {
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	many := make([]string, MaxEntries+1)
	for i := range many {
		many[i] = "m/x"
	}
	manyJSON, _ := json.Marshal(many)

	tests := []struct {
		name      string
		raw       string
		wantField string
		wantIndex int
		secret    string // entry text that must not appear in the error
	}{
		{"empty string", `{"deny":["ok/x",""]}`, "deny", 1, ""},
		{"too long", `{"allow":[` + quote(strings.Repeat("s", MaxPatternLen+1)) + `]}`, "allow", 0, "sssss"},
		{"control character", `{"required_metadata":["fine","a\u0007bellSECRET"]}`, "required_metadata", 1, "SECRET"},
		{"leading space", `{"allow":[" leadSECRET"]}`, "allow", 0, "SECRET"},
		{"trailing space", `{"deny":["trailSECRET "]}`, "deny", 0, "SECRET"},
		{"too many entries", `{"allow":` + string(manyJSON) + `}`, "allow", -1, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(json.RawMessage(tc.raw))
			var be *BodyError
			if !errors.As(err, &be) {
				t.Fatalf("error = %v, want *BodyError", err)
			}
			if !errors.Is(err, ErrInvalidBody) {
				t.Errorf("error does not wrap ErrInvalidBody")
			}
			if be.Field != tc.wantField || be.Index != tc.wantIndex {
				t.Errorf("Field/Index = %q/%d, want %q/%d", be.Field, be.Index, tc.wantField, tc.wantIndex)
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Errorf("error %q echoes entry text", err.Error())
			}
		})
	}
}

func TestParseAcceptsBoundaryEntry(t *testing.T) {
	entry := strings.Repeat("x", MaxPatternLen)
	raw, _ := json.Marshal(map[string][]string{"allow": {entry}})
	if _, err := Parse(raw); err != nil {
		t.Fatalf("a %d-byte entry must be accepted: %v", MaxPatternLen, err)
	}
}
