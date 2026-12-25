package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
)

func TestProbeURL(t *testing.T) {
	tests := []struct {
		name    string
		addr    string
		want    string
		wantErr bool
	}{
		{name: "empty host becomes loopback", addr: ":8080", want: "http://127.0.0.1:8080/readyz"},
		{name: "unspecified IPv4 becomes loopback", addr: "0.0.0.0:9000", want: "http://127.0.0.1:9000/readyz"},
		{name: "unspecified IPv6 becomes loopback", addr: "[::]:9000", want: "http://127.0.0.1:9000/readyz"},
		{name: "concrete host is kept", addr: "10.1.2.3:8080", want: "http://10.1.2.3:8080/readyz"},
		{name: "concrete IPv6 host is kept and bracketed", addr: "[::1]:8080", want: "http://[::1]:8080/readyz"},
		{name: "port zero has nothing to probe", addr: "127.0.0.1:0", wantErr: true},
		{name: "empty host with port zero has nothing to probe", addr: ":0", wantErr: true},
		{name: "address without a port", addr: "nonsense", wantErr: true},
		{name: "empty address", addr: "", wantErr: true},
		{name: "non-numeric port", addr: "localhost:http", wantErr: true},
		{name: "port out of range", addr: ":70000", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := probeURL(tt.addr)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("probeURL(%q) = %q, want an error", tt.addr, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("probeURL(%q): %v", tt.addr, err)
			}
			if got != tt.want {
				t.Errorf("probeURL(%q) = %q, want %q", tt.addr, got, tt.want)
			}
		})
	}
}

// addrOf returns the host:port of an httptest server.
func addrOf(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestRunHealthcheck(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	tests := []struct {
		name       string
		handler    http.HandlerFunc
		client     *http.Client
		wantCode   int
		wantStderr string // substring; empty means stderr must be empty
	}{
		{
			name:     "ready answers 200",
			handler:  func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) },
			client:   http.DefaultClient,
			wantCode: 0,
		},
		{
			name: "not ready answers 503",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"status":"not_ready"}`, http.StatusServiceUnavailable)
			},
			client:     http.DefaultClient,
			wantCode:   1,
			wantStderr: "HTTP 503",
		},
		{
			name: "redirect is not followed",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/readyz" {
					http.Redirect(w, r, "/elsewhere", http.StatusFound)
					return
				}
				w.WriteHeader(http.StatusOK)
			},
			client:     http.DefaultClient,
			wantCode:   1,
			wantStderr: "HTTP 302",
		},
		{
			name: "hung handler is cut off by the client timeout",
			handler: func(_ http.ResponseWriter, r *http.Request) {
				select {
				case <-release:
				case <-r.Context().Done():
				}
			},
			client:     &http.Client{Timeout: 50 * time.Millisecond},
			wantCode:   1,
			wantStderr: "healthcheck:",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()
			var stderr bytes.Buffer
			got := runHealthcheck(t.Context(), config{DataAddr: addrOf(t, srv)}, tt.client, &stderr)
			if got != tt.wantCode {
				t.Errorf("exit = %d, want %d (stderr %q)", got, tt.wantCode, stderr.String())
			}
			checkStderr(t, stderr.String(), tt.wantStderr)
		})
	}

	t.Run("closed port is unhealthy", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		addr := addrOf(t, srv)
		srv.Close()
		var stderr bytes.Buffer
		if got := runHealthcheck(t.Context(), config{DataAddr: addr}, http.DefaultClient, &stderr); got != 1 {
			t.Errorf("exit = %d, want 1", got)
		}
		checkStderr(t, stderr.String(), "healthcheck:")
	})

	t.Run("unprobeable address is unhealthy", func(t *testing.T) {
		var stderr bytes.Buffer
		if got := runHealthcheck(t.Context(), config{DataAddr: ":0"}, http.DefaultClient, &stderr); got != 1 {
			t.Errorf("exit = %d, want 1", got)
		}
		checkStderr(t, stderr.String(), "nothing to probe")
	})
}

// checkStderr asserts at most one line, containing want; an empty want means
// nothing was written.
func checkStderr(t *testing.T, got, want string) {
	t.Helper()
	if want == "" {
		if got != "" {
			t.Errorf("stderr = %q, want empty", got)
		}
		return
	}
	if !strings.Contains(got, want) {
		t.Errorf("stderr = %q, want containing %q", got, want)
	}
	if n := strings.Count(strings.TrimSuffix(got, "\n"), "\n"); n != 0 {
		t.Errorf("stderr has %d extra lines, want one line: %q", n, got)
	}
}

func TestRunHealthcheckDoesNotMutateClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	client := &http.Client{}
	_ = runHealthcheck(t.Context(), config{DataAddr: addrOf(t, srv)}, client, &bytes.Buffer{})
	if client.CheckRedirect != nil {
		t.Error("runHealthcheck set CheckRedirect on the caller's client")
	}
}

func TestHealthcheckNeverTouchesStore(t *testing.T) {
	// A closed port makes the probe fail fast without any server.
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := addrOf(t, srv)
	srv.Close()

	missing := filepath.Join(t.TempDir(), "no-such-dir", "zapway.db")
	args := []string{"-healthcheck", "-data-addr", addr, "-db-path", missing}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, envFrom(nil), &stdout, &stderr)
	if code != 1 {
		t.Errorf("exit = %d, want the probe's 1 (stderr %q)", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Dir(missing)); !os.IsNotExist(err) {
		t.Errorf("the database directory was created (stat err = %v): the probe opened the store", err)
	}
}

func TestHealthcheckSkipsSecretsInOutput(t *testing.T) {
	const password = "correct-horse-battery-staple-SECRET"
	key := testMasterKey()
	env := envFrom(map[string]string{
		"GW_MASTER_KEY":     key,
		"GW_ADMIN_EMAIL":    "admin@example.com",
		"GW_ADMIN_PASSWORD": password,
	})

	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer ok.Close()
	down := httptest.NewServer(http.NotFoundHandler())
	downAddr := addrOf(t, down)
	down.Close()

	tests := []struct {
		name     string
		addr     string
		wantCode int
	}{
		{name: "success", addr: addrOf(t, ok), wantCode: 0},
		{name: "failure", addr: downAddr, wantCode: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"-healthcheck", "-data-addr", tt.addr}, env, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit = %d, want %d", code, tt.wantCode)
			}
			for _, secret := range []string{password, key} {
				if strings.Contains(stdout.String(), secret) || strings.Contains(stderr.String(), secret) {
					t.Errorf("output contains a secret: stdout %q stderr %q", stdout.String(), stderr.String())
				}
			}
		})
	}
}

func TestHealthcheckRejectsBrokenConfig(t *testing.T) {
	var stderr bytes.Buffer
	code := run(t.Context(), []string{"-healthcheck"}, envFrom(map[string]string{"GW_MASTER_KEY": "not-a-valid-key"}), &bytes.Buffer{}, &stderr)
	if code != 2 {
		t.Errorf("exit = %d, want 2 for an invalid GW_MASTER_KEY (stderr %q)", code, stderr.String())
	}
}

func TestRunHealthcheckAgainstGateway(t *testing.T) {
	// Reserve a free port, then release it so the gateway can bind it.
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dataAddr := l.Addr().String()
	_ = l.Close()

	cfg := testConfig(dataAddr, "127.0.0.1:0")
	probe := func() int {
		return runHealthcheck(t.Context(), cfg, http.DefaultClient, &bytes.Buffer{})
	}

	g := newGateway(cfg, discardLogger(), dataplane.Deps{}, admin.Deps{})
	if got := probe(); got != 1 {
		t.Errorf("before start: exit = %d, want 1", got)
	}
	if err := g.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if got := probe(); got != 0 {
		t.Errorf("after start: exit = %d, want 0", got)
	}

	// Flip readiness exactly as shutdown does, but keep the listener up: a
	// finished shutdown would also fail the probe, by refusing the connection,
	// and so would not prove the probe tracks /readyz.
	g.ready.SetReady(false)
	if got := probe(); got != 1 {
		t.Errorf("while draining: exit = %d, want 1", got)
	}
	g.ready.SetReady(true)

	if err := g.shutdown(context.WithoutCancel(t.Context())); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if got := probe(); got != 1 {
		t.Errorf("after shutdown: exit = %d, want 1", got)
	}
}
