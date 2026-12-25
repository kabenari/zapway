package main

import (
	"bytes"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// allowedHeaders are the only upstream response headers a fixture keeps.
var allowedHeaders = []string{"Content-Type", "Retry-After"}

// allowHeaders keeps only allowlisted headers.
func allowHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for _, name := range allowedHeaders {
		if v := h.Get(name); v != "" {
			out[name] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// scrubBody replaces every occurrence of the credential with "scrubbed".
func scrubBody(body []byte, secret string) []byte {
	if secret == "" {
		return body
	}
	return bytes.ReplaceAll(body, []byte(secret), []byte("scrubbed"))
}

// suspectKey matches JSON keys that usually identify a tenant or a request.
var suspectKey = regexp.MustCompile(`"(id|request_id|organization|project|account[A-Za-z_]*|system_fingerprint)"\s*:`)

// suspectKeys lists the suspect JSON keys found in body, for a human to edit.
func suspectKeys(body []byte) []string {
	seen := map[string]bool{}
	for _, m := range suspectKey.FindAllSubmatch(body, -1) {
		seen[strings.ToLower(string(m[1]))] = true
	}
	// Keys inside an SSE body are escaped (\"id\"); catch those too.
	unescaped := bytes.ReplaceAll(body, []byte(`\"`), []byte(`"`))
	for _, m := range suspectKey.FindAllSubmatch(unescaped, -1) {
		seen[strings.ToLower(string(m[1]))] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
