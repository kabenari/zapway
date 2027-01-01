package awssign

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// TestSign: the signature names the key, region and service, covers the path
// and the body, and never holds the secret.
func TestSign(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	sign := func(path, body string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.invalid"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		c := aws.Credentials{AccessKeyID: "made-up-id", SecretAccessKey: "made-up-secret"}
		if err := Sign(t.Context(), v4.NewSigner(), req, c, []byte(body), "bedrock", "us-east-1", now); err != nil {
			t.Fatal(err)
		}
		return req.Header.Get("Authorization")
	}
	got := sign("/a%3Ab", "one")
	if !strings.HasPrefix(got, "AWS4-HMAC-SHA256 Credential=made-up-id/20261201/us-east-1/bedrock/aws4_request,") || strings.Contains(got, "made-up-secret") {
		t.Errorf("Authorization = %q", got)
	}
	if got != sign("/a%3Ab", "one") || got == sign("/a%3Ac", "one") || got == sign("/a%3Ab", "two") {
		t.Error("the signature does not follow the path and body")
	}
}
