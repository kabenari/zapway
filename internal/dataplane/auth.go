package dataplane

import (
	"net/http"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
)

// maxTokenLen bounds the presented token before it is hashed.
const maxTokenLen = 256

// authenticate returns the key for the presented bearer token or x-api-key
// (Anthropic clients), or false. Missing header, wrong scheme, empty or
// oversize token, unknown hash, disabled and expired keys all give the same
// false, so a caller cannot tell them apart. The lookup is a map keyed by the
// SHA-256 of the token (plan Risk 9, WI-3 Risk 10).
func authenticate(snap *snapshot.Snapshot, h http.Header, now time.Time) (*snapshot.Key, bool) {
	scheme, token, found := strings.Cut(strings.TrimSpace(h.Get("Authorization")), " ")
	if found && strings.EqualFold(scheme, "bearer") {
		if k, ok := keyFor(snap, token, now); ok {
			return k, true
		}
	}
	// A client logged in elsewhere sends that token as the bearer and the
	// gateway key here.
	return keyFor(snap, h.Get("X-Api-Key"), now)
}

func keyFor(snap *snapshot.Snapshot, token string, now time.Time) (*snapshot.Key, bool) {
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

// singleAuthorization refuses a request with several Authorization headers: a
// proxy and the gateway could disagree on which one counts.
func singleAuthorization(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Authorization")) > 1 {
			writeError(w, errInvalidRequest("Only one Authorization header is allowed."))
			return
		}
		if len(r.Header.Values("X-Api-Key")) > 1 {
			writeError(w, errInvalidRequest("Only one x-api-key header is allowed."))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// writeUnauthorized writes the uniform 401 in the shape of surface.
func writeUnauthorized(w http.ResponseWriter, surface canonical.Surface) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeErrorFor(w, surface, errUnauthorized)
}
