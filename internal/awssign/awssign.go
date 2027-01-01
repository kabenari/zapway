// Package awssign signs requests to AWS with Signature Version 4. The bedrock
// provider and the Bedrock guardrail check share it.
package awssign

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// Sign signs req in place for service. The signer canonicalises
// req.URL.EscapedPath(), which is the path that is sent.
func Sign(ctx context.Context, s *v4.Signer, req *http.Request, c aws.Credentials, body []byte, service, region string, now time.Time) error {
	sum := sha256.Sum256(body)
	return s.SignHTTP(ctx, c, req, hex.EncodeToString(sum[:]), service, region, now)
}
