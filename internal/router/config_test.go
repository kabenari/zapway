package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseValidConfigs(t *testing.T) {
	files, _ := filepath.Glob("testdata/configs/*.json")
	n := 0
	for _, f := range files {
		raw, err := os.ReadFile(f) //nolint:gosec // G304: f comes from Glob over testdata
		must(t, err)
		var group map[string]fixture
		must(t, json.Unmarshal(raw, &group))
		for name, fx := range group {
			if len(fx.Config) == 0 {
				continue
			}
			n++
			if _, err := Parse(fx.Config); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	if n == 0 {
		t.Fatal("no fixture configs parsed")
	}
}

func nestedBody(depth int) string {
	s := `{"model":"a/m"}`
	for i := 1; i < depth; i++ {
		s = `{"targets":[` + s + `]}`
	}
	return s
}

func manyNodes(n int) string {
	kids := make([]string, n)
	for i := range kids {
		kids[i] = `{"model":"a/m"}`
	}
	return `{"strategy":{"mode":"fallback"},"targets":[` + strings.Join(kids, ",") + `]}`
}

func TestParseRejectsInvalid(t *testing.T) {
	two := `"targets":[{"model":"a/m"},{"model":"b/m"}]`
	tests := map[string]string{
		"unknown mode":             `{"strategy":{"mode":"random"},` + two + `}`,
		"saver on another mode":    `{"strategy":{"mode":"fallback","saver":{"at_percent":50,"model":"a/m"}},` + two + `}`,
		"saver percent 0":          `{"strategy":{"mode":"headroom","saver":{"at_percent":0,"model":"a/m"}},` + two + `}`,
		"saver percent 100":        `{"strategy":{"mode":"headroom","saver":{"at_percent":100,"model":"a/m"}},` + two + `}`,
		"saver without a slug":     `{"strategy":{"mode":"headroom","saver":{"at_percent":50,"model":"m"}},` + two + `}`,
		"headroom of groups":       `{"strategy":{"mode":"headroom"},"targets":[{"targets":[{"model":"a/m"}]},{"model":"b/m"}]}`,
		"headroom all weight 0":    `{"strategy":{"mode":"headroom"},"targets":[{"model":"a/m","weight":0}]}`,
		"unknown backoff":          `{"model":"a/m","retry":{"attempts":1,"backoff":"quadratic"}}`,
		"single with two targets":  `{"strategy":{"mode":"single"},` + two + `}`,
		"mode missing with two":    `{` + two + `}`,
		"empty targets array":      `{"strategy":{"mode":"fallback"},"targets":[]}`,
		"leaf without slash":       `{"model":"just-an-alias"}`,
		"leaf with empty provider": `{"model":"/m"}`,
		"leaf with targets":        `{"model":"a/m","targets":[{"model":"b/m"}]}`,
		"leaf with strategy":       `{"model":"a/m","strategy":{"mode":"fallback"}}`,
		"all weights zero":         `{"strategy":{"mode":"loadbalance"},"targets":[{"model":"a/m","weight":0},{"model":"b/m","weight":0}]}`,
		"negative weight":          `{"strategy":{"mode":"loadbalance"},"targets":[{"model":"a/m","weight":-1},{"model":"b/m"}]}`,
		"string weight":            `{"strategy":{"mode":"loadbalance"},"targets":[{"model":"a/m","weight":"NaN"},{"model":"b/m"}]}`,
		"attempts 6":               `{"model":"a/m","retry":{"attempts":6}}`,
		"attempts negative":        `{"model":"a/m","retry":{"attempts":-1}}`,
		"timeout zero":             `{"model":"a/m","request_timeout_ms":0}`,
		"timeout too large":        `{"model":"a/m","request_timeout_ms":600001}`,
		"status code 99":           `{"strategy":{"mode":"fallback","on_status_codes":[99]},` + two + `}`,
		"status code 600":          `{"model":"a/m","retry":{"attempts":1,"on_status_codes":[600]}}`,
		"on_status_codes on lb":    `{"strategy":{"mode":"loadbalance","on_status_codes":[500]},` + two + `}`,
		"nested conditions":        `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m","conditions":[{"if":{"stream":true},"then":{"model":"b/m"}}]},{"model":"b/m"}]}`,
		"nested total timeout":     `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m","total_timeout_ms":5},{"model":"b/m"}]}`,
		"conditions empty list":    `{"model":"a/m","conditions":[]}`,
		"empty if":                 `{"model":"a/m","conditions":[{"if":{},"then":{"model":"b/m"}}]}`,
		"unknown if key":           `{"model":"a/m","conditions":[{"if":{"user":"x"},"then":{"model":"b/m"}}]}`,
		"if stream not bool":       `{"model":"a/m","conditions":[{"if":{"stream":"yes"},"then":{"model":"b/m"}}]}`,
		"if metadata empty list":   `{"model":"a/m","conditions":[{"if":{"metadata.env":[]},"then":{"model":"b/m"}}]}`,
		"then missing":             `{"model":"a/m","conditions":[{"if":{"stream":true}}]}`,
		"depth 7":                  nestedBody(7),
		"65 nodes":                 manyNodes(65),
		"over 64 KiB":              `{"model":"a/m","pad":"` + strings.Repeat("x", 65<<10) + `"}`,
		"root array":               `[{"model":"a/m"}]`,
		"root string":              `"a/m"`,
		"root number":              `7`,
		"malformed":                `{"model":`,
		"empty object":             `{}`,
		"too many conditions":      `{"model":"a/m","conditions":[` + strings.Repeat(`{"if":{"stream":true},"then":{"model":"b/m"}},`, 32) + `{"if":{"stream":false},"then":{"model":"b/m"}}]}`,
		"total timeout zero":       `{"model":"a/m","total_timeout_ms":0}`,
		"retry delay out of range": `{"model":"a/m","retry":{"delay_ms":-5}}`,
		"too many status codes":    `{"model":"a/m","retry":{"on_status_codes":[` + strings.Repeat("500,", 64) + `500]}}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			err := Validate(json.RawMessage(body))
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("err = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

func TestParseDepthSixIsAccepted(t *testing.T) {
	if err := Validate(json.RawMessage(nestedBody(6))); err != nil {
		t.Fatalf("depth 6: %v", err)
	}
	if err := Validate(json.RawMessage(manyNodes(63))); err != nil { // 63 leaves + the root = 64
		t.Fatalf("64 nodes: %v", err)
	}
}

func TestParseIgnoresUnknownFields(t *testing.T) {
	body := `{"model":"a/m","cache":{"mode":"simple","ttl_s":600},"guardrails":{"input":["x"]},"zero_retention":true}`
	if err := Validate(json.RawMessage(body)); err != nil {
		t.Fatal(err)
	}
}

func TestParseEmptyBodyIsInvalid(t *testing.T) {
	for _, b := range []json.RawMessage{nil, {}, json.RawMessage("null")} {
		if err := Validate(b); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("Validate(%q) = %v, want ErrInvalidConfig", b, err)
		}
	}
}

func TestParseDefaultsAndInheritance(t *testing.T) {
	c, err := Parse(json.RawMessage(`{"strategy":{"mode":"fallback"},"retry":{"attempts":2},"request_timeout_ms":1500,
		"targets":[{"model":"a/m"},{"model":"b/m","retry":{"attempts":0}}],"stream_idle_timeout_ms":900}`))
	must(t, err)
	a, b := c.root.kids[0], c.root.kids[1]
	if a.retry.attempts != 2 || a.retry.backoff != backoffExponential || a.retry.delay != 200*time.Millisecond || a.retry.maxDelay != 5*time.Second {
		t.Errorf("inherited retry = %+v", a.retry)
	}
	if b.retry.attempts != 0 || b.retry.backoff != backoffNone {
		t.Errorf("a child's retry must replace the parent's as a whole, got %+v", b.retry)
	}
	if a.timeout != 1500*time.Millisecond || c.idle != 900*time.Millisecond {
		t.Errorf("timeout %v idle %v", a.timeout, c.idle)
	}
}

func TestConfigErrorNeverEchoesBody(t *testing.T) {
	const secret = "SENTINEL-BODY-TEXT-1f2e"
	bodies := []string{
		`{"model":"` + secret + `"}`,
		`{"model":"a/m","retry":{"backoff":"` + secret + `"}}`,
		`{"strategy":{"mode":"` + secret + `"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`,
		`{"model":"a/m","conditions":[{"if":{"` + secret + `":"x"},"then":{"model":"b/m"}}]}`,
		`{"model":"a/m","conditions":[{"if":{"metadata.` + secret + `":[]},"then":{"model":"b/m"}}]}`,
		`{"model":"a/m", ` + secret + `}`,
	}
	for _, b := range bodies {
		err := Validate(json.RawMessage(b))
		var ce *ConfigError
		if !errors.Is(err, ErrInvalidConfig) || !errors.As(err, &ce) {
			t.Fatalf("err = %v", err)
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(fmt.Sprintf("%+v", ce), secret) {
			t.Errorf("error echoes body text: %v", err)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{`{}`, `{"model":"a/m"}`, `[]`, `{"targets":[{"model":"a/m"}]}`, nestedBody(3), `{"conditions":[{"if":{"stream":true},"then":{"model":"a/m"}}]}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = Parse(b) })
}

func TestParseCache(t *testing.T) {
	for body, want := range map[string]Cache{
		`{}`:                {},
		`{"ttl_s":5}`:       {},
		`{"mode":"simple"}`: {TTL: 600 * time.Second, Scope: CacheScopeKey},
		`{"mode":"simple","ttl_s":999999999999,"scope":"org"}`: {TTL: 24 * time.Hour, Scope: CacheScopeOrg},
	} {
		c, err := Parse(json.RawMessage(`{"model":"a/m","cache":` + body + `}`))
		if err != nil || c.cache != want {
			t.Errorf("%s: %v %+v", body, err, c)
		}
	}
	for _, body := range []string{
		`{"model":"a/m","cache":{"mode":"semantic"}}`,
		`{"model":"a/m","cache":{"mode":"simple","scope":"all"}}`,
		`{"model":"a/m","cache":{"mode":"simple","ttl_s":0}}`,
		`{"model":"a/m","cache":true}`,
		`{"targets":[{"model":"a/m","cache":{"mode":"simple"}}]}`,
	} {
		if err := Validate(json.RawMessage(body)); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("%s: %v", body, err)
		}
	}
}
