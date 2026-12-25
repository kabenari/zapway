package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestNewID(t *testing.T) {
	id := NewID(PrefixOrg)
	suffix, ok := strings.CutPrefix(id, "org_")
	if !ok {
		t.Fatalf("NewID = %q, want org_ prefix", id)
	}
	if len(suffix) != 26 {
		t.Errorf("suffix length = %d, want 26 (%q)", len(suffix), suffix)
	}
	seen := make(map[string]struct{}, 1000)
	for range 1000 {
		seen[NewID(PrefixKey)] = struct{}{}
	}
	if len(seen) != 1000 {
		t.Errorf("got %d distinct ids out of 1000", len(seen))
	}
}

func TestValidateSlug(t *testing.T) {
	tests := []struct {
		name string
		slug string
		ok   bool
	}{
		{"simple", "azure-prod", true},
		{"single char", "a", true},
		{"dots and digits", "gpt-5.1", true},
		{"max length", strings.Repeat("a", 63), true},
		{"empty", "", false},
		{"leading dash", "-a", false},
		{"uppercase", "Azure", false},
		{"slash", "a/b", false},
		{"too long", strings.Repeat("a", 64), false},
		{"whitespace", "a b", false},
		{"trailing newline", "a\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateSlug(tt.slug)
			if (err == nil) != tt.ok {
				t.Fatalf("ValidateSlug(%q) = %v, want ok=%v", tt.slug, err, tt.ok)
			}
			if err != nil && !errors.Is(err, ErrInvalid) {
				t.Errorf("error %v does not wrap ErrInvalid", err)
			}
		})
	}
}

func TestLatencyBucket(t *testing.T) {
	tests := []struct {
		name string
		ms   int64
		want int
	}{
		{"zero", 0, 0},
		{"just under first bound", 49, 0},
		{"on first bound", 50, 0},
		{"just over first bound", 51, 1},
		{"on last bound", 30000, 8},
		{"over last bound", 30001, 9},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := LatencyBucket(tt.ms); got != tt.want {
				t.Errorf("LatencyBucket(%d) = %d, want %d", tt.ms, got, tt.want)
			}
		})
	}
}

func TestGranularityWidth(t *testing.T) {
	if GranularityMinute.Width() == 0 || GranularityHour.Width() == 0 || GranularityDay.Width() == 0 {
		t.Fatal("known granularity has zero width")
	}
	if Granularity("week").Valid() {
		t.Error("unknown granularity reported valid")
	}
}

func TestProviderCredentialNeverFormatsCiphertext(t *testing.T) {
	const secret = "v1:c2VjcmV0LWNpcGhlcnRleHQtZm9yLXRlc3Rz" //nolint:gosec // G101: a fake ciphertext for the redaction test
	c := ProviderCredential{ID: "cred_1", ProviderID: "prov_1", Label: "primary", Ciphertext: secret, KeyVersion: 1, Weight: 1, Enabled: true}

	var text, js bytes.Buffer
	slog.New(slog.NewTextHandler(&text, nil)).Info("cred", "c", c, "p", &c)
	slog.New(slog.NewJSONHandler(&js, nil)).Info("cred", "c", c, "p", &c)
	jsonBody, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}

	outputs := map[string]string{
		"%v":        fmt.Sprintf("%v", c),
		"%+v":       fmt.Sprintf("%+v", c),
		"%#v":       fmt.Sprintf("%#v", c),
		"%s":        fmt.Sprintf("<%s>", c),
		"%v p":      fmt.Sprintf("%v", &c),
		"slog text": text.String(),
		"slog json": js.String(),
		"json":      string(jsonBody),
	}
	for name, out := range outputs {
		for i := 0; i+8 <= len(secret); i++ {
			for j := i + 8; j <= len(secret); j++ {
				if strings.Contains(out, secret[i:j]) {
					t.Fatalf("%s output leaks ciphertext fragment %q: %s", name, secret[i:j], out)
				}
			}
		}
	}
	if !strings.Contains(outputs["slog json"], redacted) {
		t.Errorf("slog json output has no redaction marker: %s", outputs["slog json"])
	}
}
