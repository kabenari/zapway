package secrets_test

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
)

func TestParseMasterKey(t *testing.T) {
	b64 := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(i + 1)
		}
		return base64.StdEncoding.EncodeToString(b)
	}
	hex64 := hex.EncodeToString(testKeyBytes())

	tests := []struct {
		name    string
		in      string
		wantErr error // nil means accepted
	}{
		{name: "valid 32 bytes base64", in: testKeyString()},
		{name: "surrounding whitespace and newline trimmed", in: "  " + testKeyString() + "\n"},
		{name: "empty returns ErrMasterKeyMissing", in: "", wantErr: secrets.ErrMasterKeyMissing},
		{name: "whitespace only returns ErrMasterKeyMissing", in: " \n", wantErr: secrets.ErrMasterKeyMissing},
		{name: "not base64", in: "this is !!! not base64 @@@", wantErr: secrets.ErrInvalidMasterKey},
		{name: "valid base64 of 16 bytes", in: b64(16), wantErr: secrets.ErrInvalidMasterKey},
		{name: "valid base64 of 33 bytes", in: b64(33), wantErr: secrets.ErrInvalidMasterKey},
		{name: "all zero key", in: base64.StdEncoding.EncodeToString(make([]byte, 32)), wantErr: secrets.ErrInvalidMasterKey},
		{name: "hex string of 64 chars", in: hex64, wantErr: secrets.ErrInvalidMasterKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mk, err := secrets.ParseMasterKey(tt.in)
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !mk.IsSet() {
					t.Error("IsSet = false, want true")
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want errors.Is %v", err, tt.wantErr)
			}
			if mk.IsSet() {
				t.Error("IsSet = true on error")
			}
			if in := strings.TrimSpace(tt.in); in != "" && strings.Contains(err.Error(), in) {
				t.Errorf("error text contains the input: %q", err)
			}
		})
	}
}

func TestMasterKeyZeroValueIsNotSet(t *testing.T) {
	if (secrets.MasterKey{}).IsSet() {
		t.Error("zero MasterKey: IsSet = true")
	}
}
