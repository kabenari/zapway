package main

import (
	"io"
	"strings"
	"testing"
)

func TestParseConfigPublicURL(t *testing.T) {
	for _, tc := range []struct {
		env     string
		args    []string
		want    string
		wantErr bool
	}{
		{},
		{env: "https://gw.example.test", want: "https://gw.example.test"},
		{env: "https://a.test", args: []string{"-public-url", "http://b.test:8080/gw"}, want: "http://b.test:8080/gw"},
		{env: "gw.example.test", wantErr: true},
		{env: "ftp://gw.example.test", wantErr: true},
		{env: "https://user:secret@gw.example.test", wantErr: true}, //nolint:gosec // a fake credential that must be refused
		{env: "https://gw.example.test?k=v", wantErr: true},
	} {
		cfg, _, err := parseConfig(tc.args, func(k string) string {
			if k == "GW_PUBLIC_URL" {
				return tc.env
			}
			return ""
		}, io.Discard)
		if (err != nil) != tc.wantErr || cfg.PublicURL != tc.want {
			t.Errorf("%q %v: url %q, err %v", tc.env, tc.args, cfg.PublicURL, err)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("error echoes the value: %v", err)
		}
	}
}
