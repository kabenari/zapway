package dataplane

import (
	"net/http"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
)

// maxTokenLen bounds the presented token before it is hashed.
const maxTokenLen = 256

// authenticate returns the key for the presented bearer token, or false.
// Missing header, wrong scheme, empty or oversize token, unknown hash,
// disabled and expired keys all give the same false, so a caller cannot tell
// them apart. The lookup is a map keyed by the SHA-256 of the token (plan
// Risk 9, WI-3 Risk 10).
func authenticate(snap *snapshot.Snapshot, h http.Header, now time.Time) (*snapshot.Key, bool) {
	scheme, token, found := strings.Cut(strings.TrimSpace(h.Get("Authorization")), " ")
	if !found || !strings.EqualFold(scheme, "bearer") {
		return nil, false
	}
	token = strings.TrimSpace(token)
	if token == "" || len(token) > maxTokenLen {
		return nil, false
	}
	k, ok := snap.Key(secrets.HashKey(token))
	if !ok || k == nil || k.Disabled {
		return nil, false
	}
	if !k.ExpiresAt.IsZero() && !now.Before(k.ExpiresAt) {
		return nil, false
	}
	return k, true
}

// writeUnauthorized writes the uniform 401.
func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, errUnauthorized)
}
