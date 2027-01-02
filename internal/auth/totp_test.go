package auth

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 appendix B, SHA-1, 8 digits.
func TestHOTPMatchesRFC6238(t *testing.T) {
	key := []byte("12345678901234567890")
	for unix, want := range map[uint64]string{59: "94287082", 1111111109: "07081804", 1234567890: "89005924", 20000000000: "65353130"} {
		if got := hotp(key, unix/30, 8); got != want {
			t.Errorf("T=%d: %s, want %s", unix, got, want)
		}
	}
}

func TestVerifyTOTPWindow(t *testing.T) {
	secret, now := NewTOTPSecret(), time.Unix(1_800_000_015, 0)
	for offset, want := range map[time.Duration]bool{-60 * time.Second: false, -30 * time.Second: true, 0: true, 30 * time.Second: true, 60 * time.Second: false} {
		code, err := TOTPCode(secret, now.Add(offset))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := VerifyTOTP(secret, code, now); ok != want {
			t.Errorf("offset %s: accepted=%v, want %v", offset, ok, want)
		}
	}
	if !strings.HasPrefix(TOTPURL(secret, "a@b.c"), "otpauth://totp/zapway:a@b.c?") {
		t.Error(TOTPURL(secret, "a@b.c"))
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes := NewRecoveryCodes()
	if len(codes) != 10 || len(NormalizeRecoveryCode(codes[0])) != 24 || codes[0] == codes[1] {
		t.Fatalf("codes = %v", codes)
	}
	want := HashRecoveryCode("usr_1", codes[0])
	if HashRecoveryCode("usr_1", " "+strings.ToUpper(strings.ReplaceAll(codes[0], "-", " "))) != want {
		t.Error("spacing and case must not matter")
	}
	if HashRecoveryCode("usr_2", codes[0]) == want || strings.Contains(want, NormalizeRecoveryCode(codes[0])) {
		t.Error("a hash is per user and does not hold the code")
	}
}

func TestCommonPasswords(t *testing.T) {
	for _, p := range []string{"password1234", "Password123!", "P@ssw0rd2026", "123456789012", "qwertyuiop12", "aaaaaaaaaaaa",
		"abcabcabcabc", "passwordpassword", "letmein-letmein", "iloveyou1234", "administrator", "zapwayzapway", "jane.doe2026"} {
		if !IsCommonPassword(p, "jane.doe@example.com") {
			t.Errorf("%q was accepted", p)
		}
	}
	for _, p := range []string{"correct horse battery staple", "another very long password", "wrong wrong wrong wrong",
		"vR8#kq2!mZpe", "purple-giraffe-eats-toast", "my dog has 4 brown paws"} {
		if IsCommonPassword(p, "jane.doe@example.com") {
			t.Errorf("%q was refused", p)
		}
	}
}
