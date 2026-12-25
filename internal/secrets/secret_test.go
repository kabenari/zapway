package secrets_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
)

// testKeyBytes is the fixed, obviously fake master key 0x00..0x1f.
func testKeyBytes() []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

func testKeyString() string { return base64.StdEncoding.EncodeToString(testKeyBytes()) }

func testMasterKey(t testing.TB) secrets.MasterKey {
	t.Helper()
	mk, err := secrets.ParseMasterKey(testKeyString())
	if err != nil {
		t.Fatalf("ParseMasterKey: %v", err)
	}
	return mk
}

func testCipher(t testing.TB) *secrets.Cipher {
	t.Helper()
	c, err := secrets.NewCipher(testMasterKey(t))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	return c
}

// leaks reports whether out contains value or any 4-character substring of it.
func leaks(out, value string) bool {
	if strings.Contains(out, value) {
		return true
	}
	for i := 0; i+4 <= len(value); i++ {
		if strings.Contains(out, value[i:i+4]) {
			return true
		}
	}
	return false
}

func TestSecretRedactsEveryFormatter(t *testing.T) {
	// Chosen so no 4-character substring is a common word that could appear in
	// formatter output (type names, field names) for an unrelated reason.
	const value = "sk-QW7x-PLNTXT-0123456789"
	mk := testMasterKey(t)
	keyStr := testKeyString()

	type holder struct {
		Name string
		S    any
	}
	subjects := []struct {
		name  string
		v     any
		value string
	}{
		{"Secret", secrets.NewSecret(value), value},
		{"MasterKey", mk, keyStr},
	}
	verbs := []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"}

	for _, sub := range subjects {
		t.Run(sub.name, func(t *testing.T) {
			outs := map[string]string{"Sprint": fmt.Sprint(sub.v)}
			for _, verb := range verbs {
				outs["Sprintf "+verb] = fmt.Sprintf(verb, sub.v)
				outs["Sprintf nested "+verb] = fmt.Sprintf(verb, holder{Name: "n", S: sub.v})
			}

			var tb bytes.Buffer
			slog.New(slog.NewTextHandler(&tb, nil)).Info("m", "v", sub.v, "grp", holder{Name: "n", S: sub.v})
			outs["slog text"] = tb.String()
			var jb bytes.Buffer
			slog.New(slog.NewJSONHandler(&jb, nil)).Info("m", "v", sub.v, "grp", holder{Name: "n", S: sub.v})
			outs["slog json"] = jb.String()

			j, err := json.Marshal(sub.v)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			outs["json"] = string(j)
			jn, err := json.Marshal(holder{Name: "n", S: sub.v})
			if err != nil {
				t.Fatalf("json.Marshal nested: %v", err)
			}
			outs["json nested"] = string(jn)

			tm, ok := sub.v.(interface{ MarshalText() ([]byte, error) })
			if !ok {
				t.Fatal("no MarshalText")
			}
			text, err := tm.MarshalText()
			if err != nil {
				t.Fatalf("MarshalText: %v", err)
			}
			outs["MarshalText"] = string(text)

			for name, out := range outs {
				if leaks(out, sub.value) {
					t.Errorf("%s leaks the value: %q", name, out)
				}
				if !strings.Contains(out, "[redacted]") {
					t.Errorf("%s = %q, want it to contain [redacted]", name, out)
				}
			}
			// Exact forms for the scalar cases.
			for _, verb := range verbs {
				if got := fmt.Sprintf(verb, sub.v); got != "[redacted]" {
					t.Errorf("Sprintf(%s) = %q, want [redacted]", verb, got)
				}
			}
			if string(text) != "[redacted]" || string(j) != `"[redacted]"` {
				t.Errorf("MarshalText = %q, json = %q", text, j)
			}
		})
	}
}

func TestSecretJSONDecode(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "quoted string fills the value", in: `"abc"`, want: "abc"},
		{name: "number is rejected", in: `123`, wantErr: true},
		{name: "object is rejected", in: `{"a":1}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var s secrets.Secret
			err := json.Unmarshal([]byte(tt.in), &s)
			if tt.wantErr {
				if err == nil {
					t.Fatal("err = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := s.Reveal(); got != tt.want {
				t.Errorf("Reveal = %q, want %q", got, tt.want)
			}
		})
	}

	var req struct {
		APIKey secrets.Secret `json:"api_key"`
	}
	if err := json.Unmarshal([]byte(`{"api_key":"k-1"}`), &req); err != nil {
		t.Fatalf("decode struct: %v", err)
	}
	if req.APIKey.Reveal() != "k-1" {
		t.Errorf("struct field = %q", req.APIKey.Reveal())
	}
}

func TestSecretIsZero(t *testing.T) {
	if !(secrets.Secret{}).IsZero() {
		t.Error("zero Secret: IsZero = false")
	}
	if secrets.NewSecret("x").IsZero() {
		t.Error("non-empty Secret: IsZero = true")
	}
}
