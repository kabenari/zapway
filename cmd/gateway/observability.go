package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// parseOTEL reports whether OTLP trace export is on, from the standard OTEL_*
// variables. The exporter reads the values itself; this only rejects ones the
// SDK would silently replace with localhost or print in a log. Errors never
// contain a value, since endpoints and headers can carry tokens.
func parseOTEL(getenv func(string) string) (bool, error) {
	if strings.EqualFold(getenv("OTEL_SDK_DISABLED"), "true") || getenv("OTEL_TRACES_EXPORTER") == "none" {
		return false, nil
	}
	enabled := false
	for _, k := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"} {
		v := getenv(k)
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return false, fmt.Errorf("%s: want an http or https URL with a host and no user info", k)
		}
		enabled = true
	}
	if !enabled {
		return false, nil
	}
	for _, k := range []string{"OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"} {
		if v := getenv(k); v != "" && v != "http/protobuf" {
			return false, fmt.Errorf("%s: only http/protobuf is supported", k)
		}
	}
	for _, k := range []string{"OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_TRACES_HEADERS"} {
		if err := checkOTELHeaders(getenv(k)); err != nil {
			return false, fmt.Errorf("%s: %w", k, err)
		}
	}
	return true, nil
}

// checkOTELHeaders validates the "name=value,name=value" header list, whose
// values are URL-encoded.
func checkOTELHeaders(v string) error {
	if v == "" {
		return nil
	}
	bad := errors.New("want name=value pairs separated by commas, values URL-encoded")
	for _, pair := range strings.Split(v, ",") {
		name, value, ok := strings.Cut(pair, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" || strings.ContainsAny(name, " \t\"(),/:;<=>?@[\\]{}") {
			return bad
		}
		if _, err := url.PathUnescape(value); err != nil {
			return bad
		}
	}
	return nil
}
