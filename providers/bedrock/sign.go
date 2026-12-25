package bedrock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// signRequest signs req in place with SigV4 for the bedrock service. The
// signer canonicalises req.URL.EscapedPath(), which is the path that is sent.
func signRequest(ctx context.Context, s *v4.Signer, req *http.Request, c aws.Credentials, body []byte, region string, now time.Time) error {
	sum := sha256.Sum256(body)
	return s.SignHTTP(ctx, c, req, hex.EncodeToString(sum[:]), signingService, region, now)
}
