// Command record records one provider fixture from a real upstream.
//
//	ZW_RECORD_SECRET=... go run ./scripts/record -provider <id> -kind <chat|stream|tools|error|usage> \
//	    -name <fixture-name> -request <canonical-request.json> -base-url <upstream URL> \
//	    [-auth-mode <id>] [-settings '<json>'] [-call chat|stream] [-out providers/<id>/testdata] [-force]
//
// It runs a loopback recording proxy in front of the upstream, points the
// adapter's BaseURL at the proxy, makes one call through the registry, and
// writes the captured exchange as a fixture. The credential is read only from
// the environment (ZW_RECORD_SECRET): a flag would land in shell history.
//
// The scrub is deliberately conservative: it keeps only Content-Type and
// Retry-After, replaces the credential with "scrubbed", and warns about
// identifying JSON keys. A human must review every recorded fixture, and the
// conformance harness's fixture_scrub check is the backstop.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/pkg/provider/conformance"
	_ "github.com/zapway/zapway/providers/all" // links every in-tree adapter
)

const (
	secretEnv     = "ZW_RECORD_SECRET"
	maxBody       = 8 << 20
	recordTimeout = 2 * time.Minute
)

func main() {
	if err := run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr, provider.Default()); err != nil {
		fmt.Fprintln(os.Stderr, "record:", err)
		os.Exit(1)
	}
}

// exchange is the upstream reply the proxy captured.
type exchange struct {
	status int
	header http.Header
	body   []byte
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer, reg *provider.Registry) error {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		providerID = fs.String("provider", "", "provider type id (required)")
		kind       = fs.String("kind", "", "fixture kind: chat|stream|tools|error|usage (required)")
		name       = fs.String("name", "", "fixture name; also the file name (required)")
		reqPath    = fs.String("request", "", "canonical request JSON file, with a synthetic prompt (required)")
		baseURL    = fs.String("base-url", "", "real upstream base URL (required)")
		authMode   = fs.String("auth-mode", "", "manifest auth mode id; default the first")
		settings   = fs.String("settings", "", "non-secret Init settings as JSON")
		call       = fs.String("call", "", `"chat" or "stream"; default stream for kind stream, else chat`)
		out        = fs.String("out", "", "output directory; default providers/<id>/testdata")
		force      = fs.Bool("force", false, "overwrite an existing fixture")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	for flagName, v := range map[string]string{"provider": *providerID, "kind": *kind, "name": *name, "request": *reqPath, "base-url": *baseURL} {
		if v == "" {
			return fmt.Errorf("-%s is required", flagName)
		}
	}
	fk := conformance.FixtureKind(*kind)
	switch fk {
	case conformance.FixtureChat, conformance.FixtureStream, conformance.FixtureTools, conformance.FixtureError, conformance.FixtureUsage:
	default:
		return fmt.Errorf("unknown -kind %q", *kind)
	}
	if strings.ContainsAny(*name, `/\`) || strings.HasSuffix(*name, ".json") {
		return fmt.Errorf("-name %q must be a bare fixture name", *name)
	}
	callMode := *call
	if callMode == "" {
		callMode = "chat"
		if fk == conformance.FixtureStream {
			callMode = "stream"
		}
	}
	if callMode != "chat" && callMode != "stream" {
		return fmt.Errorf("unknown -call %q", callMode)
	}
	dir := *out
	if dir == "" {
		dir = filepath.Join("providers", *providerID, "testdata")
	}
	target := filepath.Join(dir, *name+".json")
	if _, err := os.Stat(target); err == nil && !*force {
		return fmt.Errorf("%s exists; use -force to overwrite", target)
	}

	rawReq, err := os.ReadFile(*reqPath)
	if err != nil {
		return err
	}
	var req canonical.ChatRequest
	if err := json.Unmarshal(rawReq, &req); err != nil {
		return fmt.Errorf("-request: %w", err)
	}
	var settingsRaw json.RawMessage
	if *settings != "" {
		if !json.Valid([]byte(*settings)) {
			return errors.New("-settings is not valid JSON")
		}
		settingsRaw = json.RawMessage(*settings)
	}

	p, err := reg.New(*providerID)
	if err != nil {
		return fmt.Errorf("%w (is the adapter linked in providers/all?)", err)
	}
	mode, ok := p.Manifest().Mode(*authMode)
	if !ok {
		return fmt.Errorf("provider %q has no auth mode %q", *providerID, *authMode)
	}
	secret := getenv(secretEnv)
	creds := provider.StaticPool()
	if mode.HasSecretField() {
		if secret == "" {
			return fmt.Errorf("auth mode %q needs a credential: set %s in the environment", mode.ID, secretEnv)
		}
		creds = provider.StaticPool(provider.Credential{ID: "record", Label: "record", Secret: secrets.NewSecret(secret), Weight: 1})
	}

	ctx, cancel := context.WithTimeout(context.Background(), recordTimeout)
	defer cancel()

	rec, err := newRecorder(*baseURL)
	if err != nil {
		return err
	}
	proxy := httptest.NewServer(rec)
	defer proxy.Close()

	if err := p.Init(provider.Config{ProviderID: "record", Slug: "record", BaseURL: proxy.URL, AuthMode: *authMode, Settings: settingsRaw}, creds); err != nil {
		return err
	}
	if callMode == "stream" {
		req.Stream = true
		if st, serr := p.ChatStream(ctx, &req); serr == nil {
			for {
				if _, nerr := st.Next(ctx); nerr != nil {
					break
				}
			}
			_ = st.Close()
		}
	} else {
		_, _ = p.Chat(ctx, &req) // an error reply is a valid recording for kind error
	}

	ex := rec.last()
	if ex == nil {
		return errors.New("the adapter made no upstream request, or the upstream could not be reached")
	}

	fx := conformance.Fixture{Name: *name, Kind: fk, Request: req}
	if callMode == "stream" && fk != conformance.FixtureStream {
		fx.Call = "stream"
	}
	body := scrubBody(ex.body, secret)
	fx.Upstream = conformance.Upstream{Status: ex.status, Headers: allowHeaders(ex.header)}
	if json.Valid(body) {
		fx.Upstream.Body = json.RawMessage(body)
	} else {
		fx.Upstream.BodyText = string(body)
	}

	suite := conformance.Suite{
		Factory:  func() provider.Provider { np, _ := reg.New(*providerID); return np },
		AuthMode: *authMode, Settings: settingsRaw,
	}
	if err := conformance.FillExpect(ctx, suite, &fx); err != nil {
		return fmt.Errorf("derive expect: %w", err)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: public repo directory
		return err
	}
	if err := conformance.WriteFixture(target, &fx); err != nil {
		return err
	}
	say(stdout, "wrote %s\n", target)
	if keys := suspectKeys(body); len(keys) > 0 {
		say(stderr, "warning: the body has keys that may identify a tenant or request: %s; edit them by hand\n", strings.Join(keys, ", "))
	}
	if lint := conformance.ScrubLint(mustMarshal(&fx)); len(lint) > 0 {
		say(stderr, "warning: secret-shaped strings remain in the fixture: %s\n", strings.Join(lint, ", "))
	}
	say(stdout, "review the fixture by hand before committing: no keys, account ids, tenant request ids or customer content\n")
	return nil
}

// say writes a progress line; a failed write to the terminal is not actionable.
func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

func mustMarshal(f *conformance.Fixture) []byte {
	b, _ := json.Marshal(f)
	return b
}

// recorder is a loopback proxy to one operator-chosen upstream. It buffers the
// reply, which loses streaming timing; mid-stream failures cannot be recorded.
type recorder struct {
	upstream string
	client   *http.Client
	got      chan exchange
}

func newRecorder(baseURL string) (*recorder, error) {
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return nil, fmt.Errorf("-base-url %q must be an absolute http(s) URL", baseURL)
	}
	return &recorder{
		upstream: strings.TrimRight(baseURL, "/"),
		client:   &http.Client{Timeout: recordTimeout},
		got:      make(chan exchange, 8),
	}, nil
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, in *http.Request) {
	target := r.upstream + in.URL.RequestURI()
	out, err := http.NewRequestWithContext(in.Context(), in.Method, target, in.Body) //nolint:gosec // G704: the upstream is the operator-supplied -base-url of a local recording tool
	if err != nil {
		http.Error(w, "bad upstream request", http.StatusBadGateway)
		return
	}
	for k, vs := range in.Header {
		if strings.EqualFold(k, "Accept-Encoding") {
			continue // keep bodies uncompressed so they can be recorded
		}
		out.Header[k] = vs
	}
	resp, err := r.client.Do(out) //nolint:gosec // G704: the upstream is the operator-supplied -base-url of a local recording tool
	if err != nil {
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	r.got <- exchange{status: resp.StatusCode, header: resp.Header.Clone(), body: body}
	maps.Copy(w.Header(), resp.Header)
	w.Header().Del("Content-Length")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// last returns the most recent captured exchange, or nil.
func (r *recorder) last() *exchange {
	var ex *exchange
	for {
		select {
		case e := <-r.got:
			ex = &e
		default:
			return ex
		}
	}
}
