package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/netguard"
)

func testConfig(dataAddr, adminAddr string) config {
	guard, err := netguard.New("127.0.0.0/8", "::1", "localhost")
	if err != nil {
		panic(err)
	}
	return config{Guard: guard, DataAddr: dataAddr, AdminAddr: adminAddr, LogLevel: slog.LevelInfo, LogFormat: "json", ShutdownTimeout: 5 * time.Second}
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func getStatus(t *testing.T, url string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestGatewayServesProbesOnBothListeners(t *testing.T) {
	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(), dataplane.Deps{}, admin.Deps{})
	if err := g.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	for plane, addr := range map[string]string{"data": g.dataAddr(), "admin": g.adminAddr()} {
		for _, p := range []string{"/healthz", "/readyz"} {
			if got := getStatus(t, "http://"+addr+p); got != http.StatusOK {
				t.Errorf("%s plane GET %s = %d, want 200", plane, p, got)
			}
		}
	}
	if err := g.shutdown(t.Context()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestGatewayStartFailsWhenAddressInUse(t *testing.T) {
	var lc net.ListenConfig
	busy, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()

	// Reserve a free port for the data plane, then release it so start can bind it.
	probe, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dataAddr := probe.Addr().String()
	_ = probe.Close()

	g := newGateway(testConfig(dataAddr, busy.Addr().String()), discardLogger(), dataplane.Deps{}, admin.Deps{})
	if err := g.start(); err == nil {
		t.Fatal("start succeeded, want error for the busy admin address")
	}

	// The data port must have been released again: nothing leaked.
	again, err := lc.Listen(t.Context(), "tcp", dataAddr)
	if err != nil {
		t.Fatalf("data port still held after failed start: %v", err)
	}
	_ = again.Close()
}

func TestGatewayShutdownStopsListeners(t *testing.T) {
	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(), dataplane.Deps{}, admin.Deps{})
	if err := g.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if !g.ready.Ready() {
		t.Fatal("gateway not ready after start")
	}
	dataAddr := g.dataAddr()
	if err := g.shutdown(t.Context()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if g.ready.Ready() {
		t.Error("gateway still ready after shutdown")
	}
	var d net.Dialer
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if conn, err := d.DialContext(ctx, "tcp", dataAddr); err == nil {
		_ = conn.Close()
		t.Error("connection to data address succeeded after shutdown")
	}
}
