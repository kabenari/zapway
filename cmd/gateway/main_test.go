package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store/sqlite"
)

func TestRunMasterKey(t *testing.T) {
	key := testMasterKey()
	const badKey = "not-a-valid-key-SECRETVALUE"
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	tests := []struct {
		name       string
		env        string
		wantCode   int
		wantStderr []string
	}{
		{name: "valid master key logs master key loaded and never prints the key", env: key, wantCode: 0, wantStderr: []string{"master key loaded", "key_version=1", "gateway stopped"}},
		{name: "unset master key warns and still starts", env: "", wantCode: 0, wantStderr: []string{"GW_MASTER_KEY is not set", "gateway started"}},
		{name: "invalid master key exits 2 and names the variable", env: badKey, wantCode: 2, wantStderr: []string{"GW_MASTER_KEY"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			getenv := func(k string) string {
				if k == "GW_MASTER_KEY" {
					return tt.env
				}
				return ""
			}
			args := []string{"-log-format", "text", "-data-addr", "127.0.0.1:0", "-admin-addr", "127.0.0.1:0", "-db-path", filepath.Join(t.TempDir(), "gw.db")}
			var stdout, stderr bytes.Buffer
			code := run(cancelled, args, getenv, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d\nstderr: %s", code, tt.wantCode, stderr.String())
			}
			for _, s := range tt.wantStderr {
				if !strings.Contains(stderr.String(), s) {
					t.Errorf("stderr missing %q:\n%s", s, stderr.String())
				}
			}
			for _, secret := range []string{key, badKey} {
				if strings.Contains(stderr.String(), secret) || strings.Contains(stdout.String(), secret) {
					t.Errorf("output contains the key value:\n%s", stderr.String())
				}
			}
		})
	}
}

func TestRun(t *testing.T) {
	var lc net.ListenConfig
	busy, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	busyAddr := busy.Addr().String()

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	// In args, "{db}" becomes a database file inside the test's temp dir, so
	// tests never write into the repo, and "{blocked}" becomes a path whose
	// parent is a regular file, which cannot be created.
	tests := []struct {
		name       string
		ctx        context.Context
		args       []string
		wantCode   int
		wantStdout []string
		wantStderr []string
		check      func(t *testing.T, dbPath string)
	}{
		{
			name:       "-version prints version and exits 0",
			ctx:        t.Context(),
			args:       []string{"-version"},
			wantCode:   0,
			wantStdout: []string{"gateway dev (commit none)"},
		},
		{
			name:       "unknown flag exits 2",
			ctx:        t.Context(),
			args:       []string{"-nope"},
			wantCode:   2,
			wantStderr: []string{"flag provided but not defined"},
		},
		{
			name:       "invalid config exits 2",
			ctx:        t.Context(),
			args:       []string{"-log-format", "xml"},
			wantCode:   2,
			wantStderr: []string{"invalid log format"},
		},
		{
			name:       "empty db-path exits 2",
			ctx:        t.Context(),
			args:       []string{"-db-path", ""},
			wantCode:   2,
			wantStderr: []string{"db-path must not be empty"},
		},
		{
			name:       "port in use exits 1 and names the address",
			ctx:        t.Context(),
			args:       []string{"-data-addr", "127.0.0.1:0", "-admin-addr", busyAddr, "-db-path", "{db}"},
			wantCode:   1,
			wantStderr: []string{"store opened", "gateway failed to start", busyAddr},
		},
		{
			// The snapshot manager is stopped before the store closes, so the
			// file is free again once run returns.
			name:       "port in use stops the snapshot manager and closes the store",
			ctx:        t.Context(),
			args:       []string{"-data-addr", "127.0.0.1:0", "-admin-addr", busyAddr, "-db-path", "{db}"},
			wantCode:   1,
			wantStderr: []string{"snapshot loaded", "gateway failed to start"},
			check: func(t *testing.T, dbPath string) {
				// The file can be reopened and used after run returns.
				st, err := sqlite.Open(t.Context(), sqlite.Options{Path: dbPath})
				if err != nil {
					t.Fatalf("reopen after run: %v", err)
				}
				if err := st.Close(); err != nil {
					t.Fatalf("close after reopen: %v", err)
				}
			},
		},
		{
			name:       "unwritable db path exits 1 and names the path",
			ctx:        t.Context(),
			args:       []string{"-data-addr", "127.0.0.1:0", "-admin-addr", "127.0.0.1:0", "-db-path", "{blocked}"},
			wantCode:   1,
			wantStderr: []string{"store failed to open", "plain"},
		},
		{
			name:       "already-cancelled context opens the store, starts, stops, exits 0",
			ctx:        cancelled,
			args:       []string{"-data-addr", "127.0.0.1:0", "-admin-addr", "127.0.0.1:0", "-db-path", "{db}"},
			wantCode:   0,
			wantStderr: []string{"store opened", "schema_version=32", "snapshot loaded", "snapshot_version=1", "gateway started", "gateway stopped"},
			check: func(t *testing.T, dbPath string) {
				if _, err := os.Stat(dbPath); err != nil {
					t.Errorf("database file missing after run: %v", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "gw.db")
			plain := filepath.Join(dir, "plain")
			if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			blocked := filepath.Join(plain, "sub", "gw.db")

			args := make([]string, len(tt.args))
			for i, a := range tt.args {
				a = strings.ReplaceAll(a, "{db}", dbPath)
				args[i] = strings.ReplaceAll(a, "{blocked}", blocked)
			}

			var stdout, stderr bytes.Buffer
			code := run(tt.ctx, append([]string{"-log-format", "text"}, args...), func(string) string { return "" }, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d\nstderr: %s", code, tt.wantCode, stderr.String())
			}
			for _, s := range tt.wantStdout {
				if !strings.Contains(stdout.String(), s) {
					t.Errorf("stdout missing %q:\n%s", s, stdout.String())
				}
			}
			for _, s := range tt.wantStderr {
				if !strings.Contains(stderr.String(), s) {
					t.Errorf("stderr missing %q:\n%s", s, stderr.String())
				}
			}
			if tt.check != nil {
				tt.check(t, dbPath)
			}
		})
	}
}
