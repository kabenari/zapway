// Package credpool is the runtime credential pool of one provider. It implements
// provider.CredentialPool: smooth weighted round-robin over the credentials
// that are not cooling down, and a per-credential cooldown driven by Report.
//
// # Selection
//
// Pick uses the smooth weighted round-robin of nginx. It is deterministic and
// interleaves picks: weights 5, 1, 1 give a a b a c a a, not a a a a a b c.
// When a credential enters or leaves the available set, the per-credential
// counters are zeroed, so a credential never returns carrying stale credit or
// debt. Long-run proportions over a stable period are exact; the split inside
// a window that contains a cooldown is approximate.
//
// # Cooldown
//
// Report puts a credential on cooldown on gwerr.KindQuota (429) and on
// gwerr.KindAuth (401/403). A quota cooldown lasts as long as the provider's
// Retry-After when it sent one, otherwise it follows a doubling ladder from
// Options.BaseCooldown. Both are clamped to [1s, Options.MaxCooldown], so a
// hostile Retry-After cannot sideline a key for a day. An auth cooldown lasts
// Options.AuthCooldown. Other error kinds, and context cancellation, say
// something about the target or the caller, not the credential, and change
// nothing.
//
// # When every credential is cooling
//
// Pick does not fail locally. It returns the credential whose cooldown ends
// soonest. A provider with one credential must keep forwarding, and the
// upstream stays the arbiter: a further 429 grows the ladder, a success
// recovers the credential.
//
// # Secrets
//
// The pool holds secrets.Secret values, which redact themselves in every
// formatter. It logs only the credential ID and label, never the secret, the
// error text or any request data. State carries no secret.
//
// The pool is pure in-memory state and never touches the database. The package
// imports only pkg/provider, pkg/gwerr and the standard library.
package credpool
