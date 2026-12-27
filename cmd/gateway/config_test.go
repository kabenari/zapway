package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func envFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseConfig(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		want    config
		wantErr string
	}{
		{
			name: "defaults",
			want: config{DataAddr: ":8080", AdminAddr: "127.0.0.1:8081", LogLevel: slog.LevelInfo, LogFormat: "json", ShutdownTimeout: 30 * time.Second, DBPath: "data/zapway.db"},
		},
		{
			name: "flags override defaults",
			args: []string{"-data-addr", "127.0.0.1:9000", "-admin-addr", "127.0.0.1:9001", "-log-level", "debug", "-log-format", "text", "-shutdown-timeout", "5s"},
			want: config{DataAddr: "127.0.0.1:9000", AdminAddr: "127.0.0.1:9001", LogLevel: slog.LevelDebug, LogFormat: "text", ShutdownTimeout: 5 * time.Second, DBPath: "data/zapway.db"},
		},
		{
			name: "env supplies defaults",
			env: map[string]string{
				"GW_DATA_ADDR": ":7000", "GW_ADMIN_ADDR": ":7001", "GW_LOG_LEVEL": "warn",
				"GW_LOG_FORMAT": "text", "GW_SHUTDOWN_TIMEOUT": "2m", "GW_DB_PATH": "/var/lib/zapway/env.db",
			},
			want: config{DataAddr: ":7000", AdminAddr: ":7001", LogLevel: slog.LevelWarn, LogFormat: "text", ShutdownTimeout: 2 * time.Minute, DBPath: "/var/lib/zapway/env.db"},
		},
		{
			name: "flag beats env",
			args: []string{"-data-addr", ":9000", "-log-level", "error", "-shutdown-timeout", "1s"},
			env:  map[string]string{"GW_DATA_ADDR": ":7000", "GW_LOG_LEVEL": "debug", "GW_SHUTDOWN_TIMEOUT": "1m"},
			want: config{DataAddr: ":9000", AdminAddr: "127.0.0.1:8081", LogLevel: slog.LevelError, LogFormat: "json", ShutdownTimeout: time.Second, DBPath: "data/zapway.db"},
		},
		{
			name: "db-path flag",
			args: []string{"-db-path", "/tmp/gw.db"},
			want: config{DataAddr: ":8080", AdminAddr: "127.0.0.1:8081", LogLevel: slog.LevelInfo, LogFormat: "json", ShutdownTimeout: 30 * time.Second, DBPath: "/tmp/gw.db"},
		},
		{
			name: "db-path from env",
			env:  map[string]string{"GW_DB_PATH": "/tmp/env.db"},
			want: config{DataAddr: ":8080", AdminAddr: "127.0.0.1:8081", LogLevel: slog.LevelInfo, LogFormat: "json", ShutdownTimeout: 30 * time.Second, DBPath: "/tmp/env.db"},
		},
		{
			name: "flag beats env for db-path",
			args: []string{"-db-path", "/tmp/flag.db"},
			env:  map[string]string{"GW_DB_PATH": "/tmp/env.db"},
			want: config{DataAddr: ":8080", AdminAddr: "127.0.0.1:8081", LogLevel: slog.LevelInfo, LogFormat: "json", ShutdownTimeout: 30 * time.Second, DBPath: "/tmp/flag.db"},
		},
		{name: "empty db-path rejected", args: []string{"-db-path", ""}, wantErr: "db-path must not be empty"},
		{name: "blank db-path rejected", args: []string{"-db-path", "  "}, wantErr: "db-path must not be empty"},
		{name: "invalid log level rejected", args: []string{"-log-level", "loud"}, wantErr: "invalid log level"},
		{name: "invalid log format rejected", args: []string{"-log-format", "xml"}, wantErr: "invalid log format"},
		{name: "address without port rejected", args: []string{"-data-addr", "localhost"}, wantErr: "invalid data-addr"},
		{name: "non-numeric port rejected", args: []string{"-admin-addr", ":http"}, wantErr: "invalid admin-addr"},
		{name: "out-of-range port rejected", args: []string{"-admin-addr", ":70000"}, wantErr: "invalid admin-addr"},
		{name: "identical data and admin addresses rejected", args: []string{"-data-addr", ":9000", "-admin-addr", ":9000"}, wantErr: "separate listeners"},
		{
			name: "identical port-0 addresses allowed",
			args: []string{"-data-addr", "127.0.0.1:0", "-admin-addr", "127.0.0.1:0"},
			want: config{DataAddr: "127.0.0.1:0", AdminAddr: "127.0.0.1:0", LogLevel: slog.LevelInfo, LogFormat: "json", ShutdownTimeout: 30 * time.Second, DBPath: "data/zapway.db"},
		},
		{name: "non-positive shutdown timeout rejected", args: []string{"-shutdown-timeout", "0s"}, wantErr: "shutdown-timeout must be positive"},
		{name: "invalid GW_SHUTDOWN_TIMEOUT names the variable", env: map[string]string{"GW_SHUTDOWN_TIMEOUT": "soon"}, wantErr: "GW_SHUTDOWN_TIMEOUT"},
		{name: "unknown flag rejected", args: []string{"-nope"}, wantErr: "flag provided but not defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			got, showVersion, err := parseConfig(tt.args, envFrom(tt.env), &stderr)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("err = nil, want containing %q", tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %q, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if showVersion {
				t.Error("showVersion = true, want false")
			}
			// The WI-8 fields have their own tests below; cases here that do not
			// set them expect the defaults.
			if tt.want.RequestTimeout == 0 {
				tt.want.RequestTimeout = 30 * time.Second
			}
			if tt.want.BodyReadTimeout == 0 {
				tt.want.BodyReadTimeout = time.Minute
			}
			if tt.want.MaxBodyBytes == 0 {
				tt.want.MaxBodyBytes = 20971520
			}
			if tt.want.UsageQueueSize == 0 {
				tt.want.UsageQueueSize = 8192
			}
			if tt.want.SessionTTL == 0 { // WI-10: default session lifetime
				tt.want.SessionTTL = 12 * time.Hour
			}
			if tt.want.JobRetention == 0 { // WI-61: default job retention
				tt.want.JobRetention = 24 * time.Hour
			}
			if tt.want.LogRetention == 0 { // WI-29: default request-log retention
				tt.want.LogRetention = 7 * 24 * time.Hour
			}
			if got != tt.want {
				t.Errorf("config = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParseConfigUsageQueueSize(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		want    int
		wantErr string
	}{
		{name: "default", want: 8192},
		{name: "env", env: map[string]string{"GW_USAGE_QUEUE_SIZE": "1024"}, want: 1024},
		{name: "flag beats env", args: []string{"-usage-queue-size", "64"}, env: map[string]string{"GW_USAGE_QUEUE_SIZE": "1024"}, want: 64},
		{name: "minimum accepted", args: []string{"-usage-queue-size", "16"}, want: 16},
		{name: "15 rejected", args: []string{"-usage-queue-size", "15"}, wantErr: "usage-queue-size must be at least 16"},
		{name: "zero rejected", args: []string{"-usage-queue-size", "0"}, wantErr: "usage-queue-size must be at least 16"},
		{name: "bad env names the variable", env: map[string]string{"GW_USAGE_QUEUE_SIZE": "big"}, wantErr: "GW_USAGE_QUEUE_SIZE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := parseConfig(tt.args, envFrom(tt.env), &bytes.Buffer{})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.UsageQueueSize != tt.want {
				t.Errorf("UsageQueueSize = %d, want %d", got.UsageQueueSize, tt.want)
			}
		})
	}
}

func TestParseConfigRequestTimeout(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		want    time.Duration
		wantErr string
	}{
		{name: "default", want: 30 * time.Second},
		{name: "env", env: map[string]string{"GW_REQUEST_TIMEOUT": "45s"}, want: 45 * time.Second},
		{name: "flag beats env", args: []string{"-request-timeout", "5s"}, env: map[string]string{"GW_REQUEST_TIMEOUT": "45s"}, want: 5 * time.Second},
		{name: "zero rejected", args: []string{"-request-timeout", "0s"}, wantErr: "request-timeout must be positive"},
		{name: "negative rejected", args: []string{"-request-timeout", "-1s"}, wantErr: "request-timeout must be positive"},
		{name: "bad env names the variable", env: map[string]string{"GW_REQUEST_TIMEOUT": "soon"}, wantErr: "GW_REQUEST_TIMEOUT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := parseConfig(tt.args, envFrom(tt.env), &bytes.Buffer{})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.RequestTimeout != tt.want {
				t.Errorf("RequestTimeout = %s, want %s", got.RequestTimeout, tt.want)
			}
		})
	}
}

func TestParseConfigMaxBodyBytes(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		want    int64
		wantErr string
	}{
		{name: "default", want: 20971520},
		{name: "env", env: map[string]string{"GW_MAX_BODY_BYTES": "1024"}, want: 1024},
		{name: "flag beats env", args: []string{"-max-body-bytes", "2048"}, env: map[string]string{"GW_MAX_BODY_BYTES": "1024"}, want: 2048},
		{name: "zero rejected", args: []string{"-max-body-bytes", "0"}, wantErr: "max-body-bytes must be positive"},
		{name: "negative rejected", args: []string{"-max-body-bytes", "-5"}, wantErr: "max-body-bytes must be positive"},
		{name: "bad env names the variable", env: map[string]string{"GW_MAX_BODY_BYTES": "lots"}, wantErr: "GW_MAX_BODY_BYTES"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := parseConfig(tt.args, envFrom(tt.env), &bytes.Buffer{})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.MaxBodyBytes != tt.want {
				t.Errorf("MaxBodyBytes = %d, want %d", got.MaxBodyBytes, tt.want)
			}
		})
	}
}

func TestParseConfigVersionFlag(t *testing.T) {
	_, showVersion, err := parseConfig([]string{"-version"}, envFrom(nil), &bytes.Buffer{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !showVersion {
		t.Error("showVersion = false, want true")
	}
}

func TestParseConfigHealthcheck(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		env         map[string]string
		want        bool
		wantVersion bool
		wantErr     string
	}{
		{name: "false by default"},
		{name: "flag sets it", args: []string{"-healthcheck"}, want: true},
		{name: "no environment variable turns it on", env: map[string]string{"GW_HEALTHCHECK": "true"}},
		{name: "-version wins over -healthcheck", args: []string{"-healthcheck", "-version"}, want: true, wantVersion: true},
		{name: "an invalid master key still fails", args: []string{"-healthcheck"}, env: map[string]string{"GW_MASTER_KEY": "bad"}, wantErr: "GW_MASTER_KEY"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, showVersion, err := parseConfig(tt.args, envFrom(tt.env), &bytes.Buffer{})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Healthcheck != tt.want {
				t.Errorf("Healthcheck = %v, want %v", cfg.Healthcheck, tt.want)
			}
			if showVersion != tt.wantVersion {
				t.Errorf("showVersion = %v, want %v", showVersion, tt.wantVersion)
			}
		})
	}
}

func TestParseConfigHelp(t *testing.T) {
	var stderr bytes.Buffer
	_, _, err := parseConfig([]string{"-h"}, envFrom(nil), &stderr)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("err = %v, want flag.ErrHelp", err)
	}
	for _, f := range []string{"-data-addr", "-admin-addr", "-log-level", "-log-format", "-shutdown-timeout", "-db-path", "-version"} {
		if !strings.Contains(stderr.String(), f) {
			t.Errorf("usage does not list %s:\n%s", f, stderr.String())
		}
	}
}

// testMasterKey is the obviously fake key 0x00..0x1f, base64 encoded.
func testMasterKey() string {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestParseConfigMasterKey(t *testing.T) {
	const badKey = "not-a-valid-key-SECRETVALUE"
	tests := []struct {
		name        string
		args        []string
		env         map[string]string
		wantSet     bool
		wantErr     string
		wantVersion bool
	}{
		{name: "master key unset is allowed"},
		{name: "master key from env is parsed", env: map[string]string{"GW_MASTER_KEY": testMasterKey()}, wantSet: true},
		{name: "blank master key counts as unset", env: map[string]string{"GW_MASTER_KEY": "  \n"}},
		{name: "invalid master key rejected and error excludes the value", env: map[string]string{"GW_MASTER_KEY": badKey}, wantErr: "GW_MASTER_KEY"},
		{name: "master key has no flag", args: []string{"-master-key", testMasterKey()}, wantErr: "flag provided but not defined"},
		{name: "-version ignores an invalid master key", args: []string{"-version"}, env: map[string]string{"GW_MASTER_KEY": badKey}, wantVersion: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			cfg, showVersion, err := parseConfig(tt.args, envFrom(tt.env), &stderr)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("err = nil, want containing %q", tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %q, want containing %q", err, tt.wantErr)
				}
				for _, secret := range []string{badKey, testMasterKey()} {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("error contains the key value: %q", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if showVersion != tt.wantVersion {
				t.Errorf("showVersion = %v, want %v", showVersion, tt.wantVersion)
			}
			if got := cfg.MasterKey.IsSet(); got != tt.wantSet {
				t.Errorf("MasterKey.IsSet = %v, want %v", got, tt.wantSet)
			}
		})
	}
}

func TestConfigFormatsRedactMasterKey(t *testing.T) {
	key := testMasterKey()
	cfg, _, err := parseConfig(nil, envFrom(map[string]string{"GW_MASTER_KEY": key}), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"%v", "%+v", "%#v"} {
		if out := fmt.Sprintf(verb, cfg); strings.Contains(out, key) {
			t.Errorf("Sprintf(%s) of config contains the master key", verb)
		}
	}
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("cfg", "config", cfg)
	if strings.Contains(buf.String(), key) {
		t.Error("slog of config contains the master key")
	}
}

func TestParseConfigRequestLog(t *testing.T) {
	const db, logs = "postgres://db.example/a", "postgres://logs.example/b"
	for _, tc := range []struct {
		env     map[string]string
		wantDSN string
		days    int
		wantErr bool
	}{
		{wantDSN: "", days: 7},
		{env: map[string]string{"GW_DATABASE_URL": db}, wantDSN: db, days: 7},
		{env: map[string]string{"GW_DATABASE_URL": db, "GW_LOG_DATABASE_URL": logs, "GW_LOG_RETENTION_DAYS": "30"}, wantDSN: logs, days: 30},
		{env: map[string]string{"GW_LOG_DATABASE_URL": logs}, wantDSN: logs, days: 7},
		{env: map[string]string{"GW_LOG_RETENTION_DAYS": "0"}, wantErr: true},
		{env: map[string]string{"GW_LOG_RETENTION_DAYS": "366"}, wantErr: true},
		{env: map[string]string{"GW_LOG_RETENTION_DAYS": "a week"}, wantErr: true},
	} {
		cfg, _, err := parseConfig(nil, envFrom(tc.env), &bytes.Buffer{})
		if (err != nil) != tc.wantErr {
			t.Errorf("%v: err = %v", tc.env, err)
			continue
		}
		if err == nil && (cfg.LogDatabaseURL.Reveal() != tc.wantDSN || cfg.LogRetention != time.Duration(tc.days)*24*time.Hour) {
			t.Errorf("%v: retention %v, dsn matches %v", tc.env, cfg.LogRetention, cfg.LogDatabaseURL.Reveal() == tc.wantDSN)
		}
	}
}

func TestAlertChannelSettings(t *testing.T) {
	parse := func(env map[string]string) (config, error) {
		cfg, _, err := parseConfig(nil, func(k string) string { return env[k] }, io.Discard)
		return cfg, err
	}
	cfg, err := parse(map[string]string{"GW_ALERT_WEBHOOK_URL": "https://hooks.example.test/x"})
	if err != nil || cfg.Alerts == nil || len(cfg.Alerts.senders) != 1 {
		t.Fatalf("parseConfig = %+v, %v", cfg.Alerts, err)
	}
	if _, err := parse(map[string]string{"GW_ALERT_WEBHOOK_URL": "http://127.0.0.1/x"}); err == nil {
		t.Fatal("an unlisted loopback webhook was accepted")
	}
	cfg, err = parse(map[string]string{"GW_ALERT_WEBHOOK_URL": "http://127.0.0.1/x", "GW_ALLOWED_PRIVATE_HOSTS": "127.0.0.1"})
	if err != nil || cfg.Alerts == nil || len(cfg.Alerts.senders) != 1 {
		t.Fatalf("listed loopback webhook: %+v, %v", cfg.Alerts, err)
	}
}

func TestParseConfigSecurityChecks(t *testing.T) {
	for value, off := range map[string]bool{"": false, "on": false, "off": true} {
		cfg, _, err := parseConfig(nil, envFrom(map[string]string{"GW_SECURITY_CHECKS": value}), &bytes.Buffer{})
		if err != nil || cfg.SecurityChecksOff != off {
			t.Errorf("GW_SECURITY_CHECKS=%q: off = %v, err = %v", value, cfg.SecurityChecksOff, err)
		}
	}
	if _, _, err := parseConfig([]string{"-security-checks", "no"}, envFrom(nil), &bytes.Buffer{}); err == nil {
		t.Error("an unknown value was accepted")
	}
}
