package bedrock

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	// assumeRoleDuration is the lifetime requested for assumed-role credentials.
	assumeRoleDuration = time.Hour
	// assumeRoleExpiryWindow makes the credentials cache refresh temporary
	// credentials this long before they expire.
	assumeRoleExpiryWindow = 5 * time.Minute
)

// Auth modes, as in manifest.yaml.
const (
	modeAccessKey  = "access_key"
	modeIAMRole    = "iam_role"
	modeAssumeRole = "assume_role"
)

// credBlob is the decrypted access_key credential: one JSON object keyed by
// the mode's secret field names. It redacts itself in every formatter.
type credBlob struct {
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	SessionToken    string `json:"session_token"`
}

const redacted = "[redacted]"

// LogValue implements slog.LogValuer.
func (credBlob) LogValue() slog.Value { return slog.StringValue(redacted) }

// String implements fmt.Stringer.
func (credBlob) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (credBlob) GoString() string { return redacted }

// errInvalidCredential is the fixed error for a malformed access_key blob. It
// never echoes the value.
func errInvalidCredential() *gwerr.Error {
	return gwerr.New(gwerr.KindAuth, 0, "invalid_credential",
		"credential must be a JSON object with access_key_id, secret_access_key and an optional session_token")
}

// parseCredBlob decodes the access_key credential strictly: unknown keys, a
// missing access_key_id or secret_access_key, and trailing data are rejected.
func parseCredBlob(raw string) (credBlob, error) {
	var b credBlob
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil || dec.More() {
		return credBlob{}, errInvalidCredential()
	}
	if _, err := dec.Token(); err == nil {
		return credBlob{}, errInvalidCredential() // trailing data
	}
	if b.AccessKeyID == "" || b.SecretAccessKey == "" {
		return credBlob{}, errInvalidCredential()
	}
	return b, nil
}

type staticEntry struct {
	sum      [sha256.Size]byte // of the blob, so the blob itself is not retained
	provider aws.CredentialsProvider
}

// credResolver returns the aws.CredentialsProvider for one attempt. It is safe
// for concurrent use.
type credResolver struct {
	mode        string
	region      string
	roleARN     string
	externalID  string
	sessionName string
	client      *http.Client
	stsEndpoint string                            // tests only
	loadOpts    []func(*config.LoadOptions) error // tests only

	mu     sync.Mutex
	chain  aws.CredentialsProvider // iam_role / assume_role, built lazily
	static map[string]*staticEntry // access_key, by credential id
}

func newCredResolver(mode string, s settings, client *http.Client, stsEndpoint string, loadOpts []func(*config.LoadOptions) error) *credResolver {
	return &credResolver{
		mode: mode, region: s.Region, roleARN: s.RoleARN, externalID: s.ExternalID, sessionName: s.SessionName,
		client: client, stsEndpoint: stsEndpoint, loadOpts: loadOpts,
		static: map[string]*staticEntry{},
	}
}

// needsSecret reports whether the mode takes a credential from the pool.
func (r *credResolver) needsSecret() bool { return r.mode == modeAccessKey }

// stsOptions applies the shared STS client settings.
func (r *credResolver) stsOptions(o *sts.Options) {
	o.RetryMaxAttempts = 1 // the router owns retries
	o.HTTPClient = r.client
	if r.stsEndpoint != "" {
		o.BaseEndpoint = aws.String(r.stsEndpoint)
	}
}

// forAttempt returns the credentials provider for one attempt. cred is used
// only by access_key. Errors are classified.
func (r *credResolver) forAttempt(ctx context.Context, cred provider.Credential) (aws.CredentialsProvider, error) {
	if r.mode == modeAccessKey {
		return r.staticProvider(cred)
	}
	p, err := r.chainProvider(ctx)
	if err != nil {
		return nil, classifyCredError(ctx, err)
	}
	return p, nil
}

func (r *credResolver) staticProvider(cred provider.Credential) (aws.CredentialsProvider, error) {
	blob := cred.Secret.Reveal()
	sum := sha256.Sum256([]byte(blob))
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.static[cred.ID]; e != nil && e.sum == sum {
		return e.provider, nil
	}
	b, err := parseCredBlob(blob)
	if err != nil {
		return nil, err
	}
	p := credentials.NewStaticCredentialsProvider(b.AccessKeyID, b.SecretAccessKey, b.SessionToken)
	r.static[cred.ID] = &staticEntry{sum: sum, provider: p}
	return p, nil
}

// chainProvider builds the default-chain (or assume-role) provider on first
// use. A failed build is not cached, so it is retried on the next attempt.
func (r *credResolver) chainProvider(ctx context.Context) (aws.CredentialsProvider, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.chain != nil {
		return r.chain, nil
	}
	// The default chain keeps the SDK's own HTTP client: it reads the instance
	// or container metadata endpoints, which the guarded client refuses, from
	// the environment and never from provider settings.
	opts := append([]func(*config.LoadOptions) error{
		config.WithRegion(r.region),
	}, r.loadOpts...)
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	if r.mode == modeIAMRole {
		r.chain = cfg.Credentials
		if r.chain == nil {
			return nil, errNoCredentials
		}
		return r.chain, nil
	}
	stsClient := sts.NewFromConfig(cfg, r.stsOptions)
	ar := stscreds.NewAssumeRoleProvider(stsClient, r.roleARN, func(o *stscreds.AssumeRoleOptions) {
		o.RoleSessionName = r.sessionName
		o.ExternalID = nilIfEmpty(r.externalID)
		o.Duration = assumeRoleDuration
	})
	r.chain = aws.NewCredentialsCache(ar, func(o *aws.CredentialsCacheOptions) {
		o.ExpiryWindow = assumeRoleExpiryWindow
	})
	return r.chain, nil
}

// invalidate drops a cached chain after it failed to produce credentials, so
// the next attempt reloads the environment (a role may have been attached, a
// file written).
func (r *credResolver) invalidate() {
	if r.mode == modeAccessKey {
		return
	}
	r.mu.Lock()
	r.chain = nil
	r.mu.Unlock()
}

// retrieve resolves concrete credentials for one attempt.
func (r *credResolver) retrieve(ctx context.Context, cred provider.Credential) (aws.Credentials, aws.CredentialsProvider, error) {
	p, err := r.forAttempt(ctx, cred)
	if err != nil {
		return aws.Credentials{}, nil, err
	}
	c, err := p.Retrieve(ctx)
	if err != nil {
		r.invalidate()
		return aws.Credentials{}, nil, classifyCredError(ctx, err)
	}
	return c, p, nil
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

var errNoCredentials = errors.New("no credentials found")

// Fixed codes and messages for credential failures. The SDK cause is attached
// as the unlogged Err and never rendered into Message.
const (
	codeUnavailable = "aws_credentials_unavailable"
	codeRejected    = "aws_credentials_rejected"
	codeThrottled   = "aws_sts_throttled"
	codeUnreachable = "aws_sts_unreachable"
)

var (
	rejectedCodes = map[string]bool{
		"AccessDenied": true, "AccessDeniedException": true, "InvalidClientTokenId": true,
		"ExpiredToken": true, "ExpiredTokenException": true, "SignatureDoesNotMatch": true,
		"UnrecognizedClientException": true, "InvalidIdentityToken": true, "IDPRejectedClaim": true,
		"InvalidAuthorizationMessageException": true,
	}
	throttledCodes = map[string]bool{
		"Throttling": true, "ThrottlingException": true, "RequestLimitExceeded": true, "TooManyRequestsException": true,
	}
)

// classifyCredError maps a credential or STS failure to a *gwerr.Error. A
// context error is passed through unclassified, because the caller gave up.
func classifyCredError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	var ge *gwerr.Error
	if errors.As(err, &ge) && ge != nil {
		return err
	}
	var code string
	var api smithy.APIError
	if errors.As(err, &api) {
		code = api.ErrorCode()
	}
	var status int
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		status = re.HTTPStatusCode()
	}
	var ne net.Error
	switch {
	case throttledCodes[code] || status == http.StatusTooManyRequests:
		return withCause(gwerr.KindQuota, status, codeThrottled, "AWS STS throttled the request", err)
	case rejectedCodes[code] || status == http.StatusUnauthorized || status == http.StatusForbidden:
		return withCause(gwerr.KindAuth, status, codeRejected, "AWS rejected the credentials", err)
	case status >= 500 || errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded):
		return withCause(gwerr.KindRetryable, status, codeUnreachable, "AWS credential service is unreachable", err)
	}
	return withCause(gwerr.KindAuth, status, codeUnavailable, "no usable AWS credentials were found", err)
}

func withCause(kind gwerr.Kind, status int, code, msg string, cause error) *gwerr.Error {
	e := gwerr.New(kind, status, code, msg)
	e.Err = cause
	return e
}
