// Command gwctl applies a YAML bundle to a zapway gateway through
// POST /api/v1/apply, and runs the gateway's security self-test.
//
//	gwctl apply -f bundle.yaml [-server URL] [-dry-run]
//	gwctl selftest [-server URL] [-key ID -model provider/name [-yes]]
//
// It authenticates with GWCTL_TOKEN, or GWCTL_EMAIL and GWCTL_PASSWORD (plus
// GWCTL_CODE for a user with two-step login). A
// bundle never holds a secret: a credential names an environment variable in
// secret_env, which gwctl reads.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	defaultServer = "http://127.0.0.1:8081"
	maxBundle     = 1 << 20
	usage         = "usage: gwctl apply -f bundle.yaml [-server URL] [-dry-run] [-insecure-http]\n" +
		"       gwctl selftest [-server URL] [-insecure-http] [-key ID -model provider/name [-yes]]"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.LookupEnv, os.Stdin, os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "gwctl:", err)
		os.Exit(1)
	}
}

type lookup func(string) (string, bool)

func run(ctx context.Context, args []string, env lookup, stdin io.Reader, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "selftest" {
		return selfTest(ctx, args[1:], env, stdout)
	}
	if len(args) == 0 || args[0] != "apply" {
		return errors.New(usage)
	}
	server := defaultServer
	if v, ok := env("GWCTL_SERVER"); ok && v != "" {
		server = v
	}
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	file := fs.String("f", "", "bundle file, - for stdin")
	fs.StringVar(&server, "server", server, "admin plane URL (GWCTL_SERVER)")
	dry := fs.Bool("dry-run", false, "report what would change and write nothing")
	insecure := fs.Bool("insecure-http", false, "allow plain http to a host that is not loopback")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *file == "" || fs.NArg() > 0 {
		return errors.New(usage)
	}
	base, err := checkServer(server, *insecure)
	if err != nil {
		return err
	}
	in := stdin
	if *file != "-" {
		f, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		in = f
	}
	body, err := prepare(in, env)
	if err != nil {
		return err
	}

	c, logout, err := connect(ctx, base, env)
	if err != nil {
		return err
	}
	defer logout()

	var res struct {
		Changes []struct{ Kind, Name, Action string } `json:"changes"`
	}
	path := "/api/v1/apply"
	if *dry {
		path += "?dry_run=" + strconv.FormatBool(true)
	}
	if err := c.post(ctx, path, body, &res); err != nil {
		return err
	}
	var out strings.Builder
	for _, ch := range res.Changes {
		fmt.Fprintf(&out, "%s %s %s\n", ch.Action, ch.Kind, ch.Name)
	}
	suffix := ""
	if *dry {
		suffix = " (dry run, nothing written)"
	}
	fmt.Fprintf(&out, "%d change(s)%s\n", len(res.Changes), suffix)
	_, err = io.WriteString(stdout, out.String())
	return err
}

// connect signs in with GWCTL_TOKEN, or with a password, and returns how to
// end the session it started.
func connect(ctx context.Context, base string, env lookup) (*client, func(), error) {
	c := &client{base: base, http: &http.Client{
		Timeout: promptTimeout,
		// A redirect would send the secrets in the body somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	if t, ok := env("GWCTL_TOKEN"); ok && t != "" {
		c.token = t
		return c, func() {}, nil
	}
	if err := c.login(ctx, env); err != nil {
		return nil, nil, err
	}
	return c, func() { _ = c.post(context.WithoutCancel(ctx), "/api/v1/auth/logout", nil, nil) }, nil
}

// checkServer refuses to send a password and secrets in clear text across a
// network unless asked to.
func checkServer(server string, insecure bool) (string, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("server must be an http(s) URL without credentials")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme == "http" && !loopback && !insecure {
		return "", errors.New("refusing plain http to a non-loopback host: use https or -insecure-http")
	}
	return strings.TrimRight(server, "/"), nil
}

// prepare reads a bundle, replaces every secret_env with the variable's value
// and returns it as JSON. A secret written in the file is refused. Errors never
// carry a value.
func prepare(r io.Reader, env lookup) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxBundle+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBundle {
		return nil, errors.New("bundle is larger than 1 MiB")
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, errors.New("bundle is not a YAML object")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("bundle must be a single YAML document")
	}
	providers, _ := doc["providers"].([]any)
	for i, p := range providers {
		pm, _ := p.(map[string]any)
		creds, _ := pm["credentials"].([]any)
		for j, c := range creds {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			at := fmt.Sprintf("providers[%d].credentials[%d]", i, j)
			if _, ok := cm["secret"]; ok {
				return nil, errors.New(at + ": do not write a secret in the file: name an environment variable in secret_env")
			}
			ref, ok := cm["secret_env"]
			if !ok {
				continue
			}
			name, _ := ref.(string)
			v, ok := env(name)
			if name == "" || !ok || v == "" {
				return nil, errors.New(at + ": the environment variable named by secret_env is not set")
			}
			delete(cm, "secret_env")
			cm["secret"] = v
		}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, errors.New("bundle keys must be strings")
	}
	return out, nil
}

type client struct {
	base, token string
	http        *http.Client
}

func (c *client) login(ctx context.Context, env lookup) error {
	email, _ := env("GWCTL_EMAIL")
	password, _ := env("GWCTL_PASSWORD")
	if email == "" || password == "" {
		return errors.New("set GWCTL_TOKEN, or GWCTL_EMAIL and GWCTL_PASSWORD")
	}
	creds := map[string]string{"email": email, "password": password}
	// With two-step login: a code from the app, or a recovery code. A job that
	// runs unattended should use GWCTL_TOKEN.
	if code, ok := env("GWCTL_CODE"); ok && code != "" {
		creds["code"] = code
	}
	body, err := json.Marshal(creds)
	if err != nil {
		return err
	}
	var res struct {
		Token string `json:"token"`
	}
	if err := c.post(ctx, "/api/v1/auth/login", body, &res); err != nil {
		return fmt.Errorf("login: %w", err)
	}
	c.token = res.Token
	return nil
}

// post sends a JSON body and decodes a 2xx response into out.
func (c *client) post(ctx context.Context, path string, body []byte, out any) error {
	return c.do(ctx, http.MethodPost, path, body, out)
}

// do sends a request and decodes a 2xx response into out.
func (c *client) do(ctx context.Context, method, path string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			return fmt.Errorf("%s: %s (HTTP %d)", e.Error.Code, e.Error.Message, res.StatusCode)
		}
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}
