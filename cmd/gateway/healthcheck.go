package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

// healthcheckTimeout bounds one probe. Container runtimes run the probe with
// their own timeout, so this only has to be shorter than theirs.
const healthcheckTimeout = 3 * time.Second

// probeURL turns a listen address into the loopback URL of its /readyz.
// An empty or unspecified host (":8080", "0.0.0.0:8080", "[::]:8080") becomes
// 127.0.0.1; a concrete host is kept. Port 0 is an error: there is nothing
// to probe.
func probeURL(listenAddr string) (string, error) {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", fmt.Errorf("invalid listen address %q: %w", listenAddr, err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("invalid listen address %q: nothing to probe on port %q", listenAddr, port)
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/readyz", nil
}

// runHealthcheck GETs probeURL(cfg.DataAddr) with a 3 s timeout and returns
// 0 on HTTP 200, else 1. It writes at most one line to stderr and never reads
// the store, the key or the response body.
func runHealthcheck(ctx context.Context, cfg config, client *http.Client, stderr io.Writer) int {
	url, err := probeURL(cfg.DataAddr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, healthcheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	// A redirect is never a healthy answer, so none is followed. The caller's
	// client is copied, not mutated.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		// err is a *url.Error that already names the URL.
		_, _ = fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = fmt.Fprintf(stderr, "healthcheck: %s: HTTP %d\n", url, resp.StatusCode)
		return 1
	}
	return 0
}
