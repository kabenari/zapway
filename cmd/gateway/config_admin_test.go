package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

const testAdminPassword = "an-admin-password-SECRETVALUE"

func TestParseConfigAdmin(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		env       map[string]string
		wantEmail string
		wantTTL   time.Duration
		wantErr   string
	}{
		{name: "admin email and password from env", env: map[string]string{"GW_ADMIN_EMAIL": "  Admin@Example.com ", "GW_ADMIN_PASSWORD": testAdminPassword}, wantEmail: "admin@example.com", wantTTL: 12 * time.Hour},
		{name: "admin email from flag", args: []string{"-admin-email", "a@example.com"}, env: map[string]string{"GW_ADMIN_PASSWORD": testAdminPassword}, wantEmail: "a@example.com", wantTTL: 12 * time.Hour},
		{name: "neither set is allowed", wantTTL: 12 * time.Hour},
		{name: "email without password is a usage error", env: map[string]string{"GW_ADMIN_EMAIL": "a@example.com"}, wantErr: "must be set together"},
		{name: "password without email is a usage error", env: map[string]string{"GW_ADMIN_PASSWORD": testAdminPassword}, wantErr: "must be set together"},
		{name: "short password rejected and error excludes the value", env: map[string]string{"GW_ADMIN_EMAIL": "a@example.com", "GW_ADMIN_PASSWORD": "SHORTVALUE"}, wantErr: "GW_ADMIN_PASSWORD"},
		{name: "invalid email rejected", env: map[string]string{"GW_ADMIN_EMAIL": "not-an-email", "GW_ADMIN_PASSWORD": testAdminPassword}, wantErr: "GW_ADMIN_EMAIL"},
		{name: "email with a display name rejected", env: map[string]string{"GW_ADMIN_EMAIL": "Bob <b@example.com>", "GW_ADMIN_PASSWORD": testAdminPassword}, wantErr: "GW_ADMIN_EMAIL"},
		{name: "session ttl from env", env: map[string]string{"GW_SESSION_TTL": "2h"}, wantTTL: 2 * time.Hour},
		{name: "session ttl flag beats env", args: []string{"-session-ttl", "1h"}, env: map[string]string{"GW_SESSION_TTL": "2h"}, wantTTL: time.Hour},
		{name: "session ttl of 30d accepted", args: []string{"-session-ttl", "720h"}, wantTTL: 720 * time.Hour},
		{name: "session ttl zero rejected", args: []string{"-session-ttl", "0s"}, wantErr: "session-ttl"},
		{name: "session ttl over 30d rejected", args: []string{"-session-ttl", "721h"}, wantErr: "session-ttl"},
		{name: "invalid GW_SESSION_TTL names the variable", env: map[string]string{"GW_SESSION_TTL": "long"}, wantErr: "GW_SESSION_TTL"},
		{name: "-version ignores an invalid admin password", args: []string{"-version"}, env: map[string]string{"GW_ADMIN_EMAIL": "a@example.com", "GW_ADMIN_PASSWORD": "short"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			got, version, err := parseConfig(tt.args, envFrom(tt.env), &stderr)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				for _, secret := range []string{"SHORTVALUE", testAdminPassword} {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("error contains the password: %v", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if version {
				return // -version returns before any admin variable is read
			}
			if got.AdminEmail != tt.wantEmail || got.SessionTTL != tt.wantTTL {
				t.Errorf("AdminEmail = %q, SessionTTL = %s; want %q, %s", got.AdminEmail, got.SessionTTL, tt.wantEmail, tt.wantTTL)
			}
			if tt.wantEmail != "" && got.AdminPassword.Reveal() != testAdminPassword {
				t.Error("password was not carried into the config")
			}
		})
	}
}

func TestConfigFormatsRedactAdminPassword(t *testing.T) {
	cfg, _, err := parseConfig(nil, envFrom(map[string]string{"GW_ADMIN_EMAIL": "a@example.com", "GW_ADMIN_PASSWORD": testAdminPassword}), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg)} {
		if strings.Contains(s, testAdminPassword) {
			t.Errorf("formatted config contains the password: %s", s)
		}
	}
}
