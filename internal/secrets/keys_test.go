package secrets_test

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
)

func TestHashKey(t *testing.T) {
	const want = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	got := secrets.HashKey("abc")
	if got != want {
		t.Errorf("HashKey(abc) = %s, want %s", got, want)
	}
	if again := secrets.HashKey("abc"); again != got {
		t.Errorf("HashKey not stable: %s vs %s", again, got)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(got) {
		t.Errorf("HashKey output is not 64 lowercase hex chars: %s", got)
	}
}

func TestGenerateKey(t *testing.T) {
	body := regexp.MustCompile(`^[a-z2-7]{52}$`)
	const n = 1000
	keys := make(map[string]struct{}, n)
	hashes := make(map[string]struct{}, n)
	for i := range n {
		k, err := secrets.GenerateKey()
		if err != nil {
			t.Fatalf("GenerateKey: %v", err)
		}
		pt := k.Plaintext.Reveal()
		if len(pt) != 55 || pt[:3] != "gw-" || !body.MatchString(pt[3:]) {
			t.Fatalf("key %d has the wrong shape (len %d)", i, len(pt))
		}
		if k.Hash != secrets.HashKey(pt) {
			t.Fatalf("key %d: Hash != HashKey(plaintext)", i)
		}
		if k.Prefix != pt[:9] {
			t.Fatalf("key %d: Prefix = %q, want %q", i, k.Prefix, pt[:9])
		}
		keys[pt] = struct{}{}
		hashes[k.Hash] = struct{}{}
		if i == 0 {
			for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
				if got := fmt.Sprintf(verb, k.Plaintext); got != "[redacted]" {
					t.Errorf("Sprintf(%s) of plaintext = %q", verb, got)
				}
			}
		}
	}
	if len(keys) != n || len(hashes) != n {
		t.Errorf("distinct keys = %d, hashes = %d, want %d each", len(keys), len(hashes), n)
	}
}

func TestDisplayPrefix(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want string
	}{
		{name: "normal key", key: "gw-a1b2c3d4e5f6", want: "gw-a1b2c3"},
		{name: "exactly 6 body characters", key: "gw-a1b2c3", want: "gw-a1b2c3"},
		{name: "5 body characters", key: "gw-a1b2c", want: ""},
		{name: "no gw- prefix", key: "sk-a1b2c3d4", want: ""},
		{name: "empty", key: "", want: ""},
		{name: "uppercase GW- prefix", key: "GW-a1b2c3d4", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := secrets.DisplayPrefix(tt.key); got != tt.want {
				t.Errorf("DisplayPrefix(%q) = %q, want %q", tt.key, got, tt.want)
			}
		})
	}
}

func TestHashEqual(t *testing.T) {
	h := secrets.HashKey("abc")
	tests := []struct {
		name string
		a, b string
		want bool
	}{
		{name: "equal", a: h, b: secrets.HashKey("abc"), want: true},
		{name: "one character different", a: h, b: h[:63] + "0", want: false},
		{name: "different length", a: h, b: h[:63], want: false},
		{name: "empty versus non-empty", a: "", b: h, want: false},
		{name: "uppercase versus lowercase hex", a: "ba78", b: "BA78", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := secrets.HashEqual(tt.a, tt.b); got != tt.want {
				t.Errorf("HashEqual = %v, want %v", got, tt.want)
			}
		})
	}
}
