// Package auth holds the admin plane's local authentication primitives:
// password hashing, server-side sessions and a login-failure throttle.
//
// It imports only the standard library and internal/secrets. Nothing here
// touches the data plane's virtual keys: those live in internal/secrets.
package auth
