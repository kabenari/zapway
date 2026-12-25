package bedrock

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/provider"
)

// Synthetic credentials. None is real; they only need to be recognisable so a
// leak is easy to spot.
const (
	testKeyID     = "AKIDSYNTHETIC00000001"
	testSecretKey = "synthetic-secret-access-key-00000000000001"
	testToken     = "synthetic-session-token-00000000000001"
	tempKeyID     = "ASIATEMPSYNTHETIC0001"
	tempSecretKey = "synthetic-temp-secret-key-0000000000001"
	tempToken     = "synthetic-temp-session-token-0000000001"

	testRoleARN   = "arn:aws:iam::123456789012:role/zapway-test"
	callerARN     = "arn:aws:iam::123456789012:user/synthetic"
	assumedARN    = "arn:aws:sts::123456789012:assumed-role/zapway-test/zapway"
	testAccount   = "123456789012"
	testRegion    = "us-east-1"
	testSettings  = `{"region":"us-east-1"}`
	assumeSetting = `{"region":"us-east-1","role_arn":"arn:aws:iam::123456789012:role/zapway-test","external_id":"ext-synthetic-1"}`
)

// accessKeyBlob is the access_key credential value holding the fake keys.
func accessKeyBlob(withToken bool) string {
	m := map[string]string{"access_key_id": testKeyID, "secret_access_key": testSecretKey}
	if withToken {
		m["session_token"] = testToken
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// hermeticEnv isolates the SDK default chain from the developer's machine: no
// profile, no shared files, no instance metadata, no ambient keys.
func hermeticEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE",
		"AWS_ROLE_ARN", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_SESSION_NAME",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_STS", "AWS_SESSION_TOKEN_FILE",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", empty)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", empty)
}

// setChainKeys puts the fake long-lived keys where the default chain finds them.
func setChainKeys(t *testing.T) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", testKeyID)
	t.Setenv("AWS_SECRET_ACCESS_KEY", testSecretKey)
}

// stsCall is one request the fake STS saw.
type stsCall struct {
	Action string
	KeyID  string // access key id the request was signed with
	Token  string // X-Amz-Security-Token
	Form   url.Values
}

// fakeSTS answers GetCallerIdentity and AssumeRole in the STS query protocol.
type fakeSTS struct {
	*httptest.Server

	mu         sync.Mutex
	calls      []stsCall
	arnByKey   map[string]string // access key id -> caller ARN
	assumeLife time.Duration     // lifetime reported by AssumeRole
	failStatus int               // when set, every request fails with this status
	failCode   string
}

func newFakeSTS(t *testing.T) *fakeSTS {
	t.Helper()
	f := &fakeSTS{
		arnByKey:   map[string]string{testKeyID: callerARN, tempKeyID: assumedARN},
		assumeLife: time.Hour,
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

var credentialRe = regexp.MustCompile(`Credential=([^/]+)/`)

func (f *fakeSTS) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	call := stsCall{Action: form.Get("Action"), Form: form, Token: r.Header.Get("X-Amz-Security-Token")}
	if m := credentialRe.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
		call.KeyID = m[1]
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	status, code, life := f.failStatus, f.failCode, f.assumeLife
	arn := f.arnByKey[call.KeyID]
	f.mu.Unlock()

	w.Header().Set("Content-Type", "text/xml")
	const ns = `xmlns="https://sts.amazonaws.com/doc/2011-06-15/"`
	if status != 0 {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `<ErrorResponse %s><Error><Type>Sender</Type><Code>%s</Code><Message>synthetic failure</Message></Error><RequestId>req-sts</RequestId></ErrorResponse>`, ns, code)
		return
	}
	switch call.Action {
	case "GetCallerIdentity":
		if arn == "" {
			arn = "arn:aws:iam::123456789012:user/unknown-key"
		}
		_, _ = fmt.Fprintf(w, `<GetCallerIdentityResponse %s><GetCallerIdentityResult><Arn>%s</Arn><UserId>AIDASYNTHETIC0001</UserId><Account>%s</Account></GetCallerIdentityResult><ResponseMetadata><RequestId>req-sts</RequestId></ResponseMetadata></GetCallerIdentityResponse>`, ns, arn, testAccount)
	case "AssumeRole":
		_, _ = fmt.Fprintf(w, `<AssumeRoleResponse %s><AssumeRoleResult><Credentials><AccessKeyId>%s</AccessKeyId><SecretAccessKey>%s</SecretAccessKey><SessionToken>%s</SessionToken><Expiration>%s</Expiration></Credentials><AssumedRoleUser><AssumedRoleId>AROASYNTHETIC0001:zapway</AssumedRoleId><Arn>%s</Arn></AssumedRoleUser></AssumeRoleResult><ResponseMetadata><RequestId>req-sts</RequestId></ResponseMetadata></AssumeRoleResponse>`,
			ns, tempKeyID, tempSecretKey, tempToken, time.Now().Add(life).UTC().Format(time.RFC3339), assumedARN)
	default:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `<ErrorResponse %s><Error><Type>Sender</Type><Code>InvalidAction</Code><Message>unexpected action</Message></Error><RequestId>req-sts</RequestId></ErrorResponse>`, ns)
	}
}

func (f *fakeSTS) setFail(status int, code string) {
	f.mu.Lock()
	f.failStatus, f.failCode = status, code
	f.mu.Unlock()
}

func (f *fakeSTS) setLife(d time.Duration) {
	f.mu.Lock()
	f.assumeLife = d
	f.mu.Unlock()
}

func (f *fakeSTS) all() []stsCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]stsCall(nil), f.calls...)
}

func (f *fakeSTS) count(action string) int {
	n := 0
	for _, c := range f.all() {
		if action == "" || c.Action == action {
			n++
		}
	}
	return n
}

func (f *fakeSTS) last(action string) (stsCall, bool) {
	cs := f.all()
	for i := len(cs) - 1; i >= 0; i-- {
		if cs[i].Action == action {
			return cs[i], true
		}
	}
	return stsCall{}, false
}

// runtimeCall is one request the fake runtime saw.
type runtimeCall struct {
	Method, Path, RawPath string
	Header                http.Header
	Body                  []byte
}

// fakeRuntime is a bedrock-runtime stand-in that records requests and answers
// with a fixed status, headers and body.
type fakeRuntime struct {
	*httptest.Server
	mu     sync.Mutex
	calls  []runtimeCall
	status int
	header map[string]string
	body   []byte
}

func newFakeRuntime(t *testing.T, status int, header map[string]string, body []byte) *fakeRuntime {
	t.Helper()
	f := &fakeRuntime{status: status, header: header, body: body}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, runtimeCall{Method: r.Method, Path: r.URL.Path, RawPath: r.URL.EscapedPath(), Header: r.Header.Clone(), Body: b})
		st, hd, bd := f.status, f.header, f.body
		f.mu.Unlock()
		for k, v := range hd {
			w.Header().Set(k, v)
		}
		w.WriteHeader(st)
		_, _ = w.Write(bd)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeRuntime) all() []runtimeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]runtimeCall(nil), f.calls...)
}

func (f *fakeRuntime) set(status int, header map[string]string, body []byte) {
	f.mu.Lock()
	f.status, f.header, f.body = status, header, body
	f.mu.Unlock()
}

// converseOKBody is a minimal successful Converse reply.
const converseOKBody = `{"output":{"message":{"role":"assistant","content":[{"text":"ok"}]}},"stopReason":"end_turn","usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2}}`

// initAdapter builds and Inits an adapter. base may be "". creds may be empty
// for the ambient modes.
func initAdapter(t *testing.T, mode, settings, base string, creds provider.CredentialPool, opts ...Option) *Adapter {
	t.Helper()
	p := New(opts...)
	a := p.(*Adapter)
	if creds == nil {
		creds = provider.StaticPool()
	}
	cfg := provider.Config{AuthMode: mode, Settings: json.RawMessage(settings), BaseURL: base, Slug: "bedrock-test"}
	if err := a.Init(cfg, creds); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return a
}

// keyPool is a one-credential pool for the access_key mode.
func keyPool(blob string) provider.CredentialPool {
	return provider.StaticPool(provider.Credential{ID: "cred-1", Label: "test", Secret: secrets.NewSecret(blob), Weight: 1})
}

// recordingPool wraps a pool and records Report calls.
type recordingPool struct {
	provider.CredentialPool
	mu      sync.Mutex
	reports []reportCall
}

type reportCall struct {
	ID  string
	Err error
}

func newRecordingPool(blob string) *recordingPool {
	return &recordingPool{CredentialPool: keyPool(blob)}
}

func (p *recordingPool) Report(id string, err error) {
	p.mu.Lock()
	p.reports = append(p.reports, reportCall{id, err})
	p.mu.Unlock()
	p.CredentialPool.Report(id, err)
}

func (p *recordingPool) all() []reportCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]reportCall(nil), p.reports...)
}

// switchPool returns the credential from a swappable blob under a fixed id.
type switchPool struct {
	mu   sync.Mutex
	blob string
}

func (p *switchPool) Pick(context.Context) (provider.Credential, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return provider.Credential{ID: "cred-1", Secret: secrets.NewSecret(p.blob), Weight: 1}, nil
}
func (p *switchPool) Report(string, error) {}
func (p *switchPool) set(blob string) {
	p.mu.Lock()
	p.blob = blob
	p.mu.Unlock()
}
