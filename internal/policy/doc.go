// Package policy turns the opaque policy bodies held in the config snapshot
// into one immutable Effective policy per virtual key, and answers the
// request-time questions: is this model name allowed, is a resolved target
// denied (D5), and is the required x-gw-metadata present.
//
// Policy resolution (Engine, Effective) reads only the snapshot. It does no
// I/O, starts no goroutines and holds no global state. The Admitter (see
// Admission below) is the one stateful part: in-memory counters on the request
// path, and one flusher goroutine, owned by whoever calls Start, that writes
// spend to the store.
//
// # Body
//
// A policy row's body is a JSON object. This package interprets these fields
// and ignores every other key, so later items add theirs without breaking
// stored rows:
//
//	{
//	  "allow": ["azure-prod/*", "team-default"],
//	  "deny": ["openai/gpt-5-pro", "huggingface/*"],
//	  "required_metadata": ["feature", "env"],
//	  "rate_limits": { "rpm": 600, "tpm": 200000 },
//	  "budget_enforcement": "strict",
//	  "default_output_reservation": 2048
//	}
//
// # Merge
//
// Policies attach to an org, a team and a key and merge least specific first:
//
//   - allow: every scope that sets the field must match. An absent or null
//     field says nothing; an empty list allows nothing.
//   - deny: the union of every scope. A key can never lift an org's deny.
//   - required_metadata: the union of every scope.
//   - rate_limits: the smallest non-zero value, per field. 0 means no limit at
//     that level and lifts nothing. The limits apply per key: an org-level rpm
//     caps each key, it is not an org-wide total.
//   - budget_enforcement ("soft" or "strict", default soft): strict if any
//     scope says strict.
//   - default_output_reservation (tokens, default 4096): the largest set value.
//   - skills: any scope that says false wins. tracing: the most specific scope
//     that says wins. zero_retention: any
//     scope that says true wins.
//
// # Completeness
//
// A key is usable only when its own policy states allow, rate_limits.rpm and
// rate_limits.tpm, and it has a key budget or "unlimited_budget": true
// (Effective.Complete). The data plane refuses any other key.
//
// Budgets are not in the body. They live in the budgets table and every
// budget in scope (key, team, org) applies at once.
//
// # Admission (D3)
//
// Admitter.Admit applies, in order, an RPM token bucket, a TPM token bucket
// and the budgets. Each request reserves its estimated cost (estimated input
// tokens plus an output reservation, priced at the most expensive candidate
// target) against every budget in scope, and Ticket.Settle charges the actual
// cost when the response or stream ends. A client disconnect settles with the
// tokens counted so far. Ticket.Release returns everything when a request ends
// with no usage and no provider was contacted; after a provider was contacted
// Ticket.Abandon returns only the money and keeps the RPM and TPM charge. A
// budget never admits a target without a price (ErrUnpriced), and n and the
// output limit are capped (MaxChoices, MaxOutputTokens). The output reservation is the request's max_tokens, else
// min(default_output_reservation, the model's maximum output).
//
//   - soft (default) admits while every budget's balance, counting other
//     requests' reservations, is above zero. It never cuts a stream and may
//     settle into a negative balance, which then refuses further requests.
//   - strict admits only while the whole reservation leaves every balance
//     above zero. Otherwise it clamps max_tokens to what remains, or refuses
//     with a QuotaError when fewer than StrictMinOutput (256) tokens fit.
//
// Budget periods are UTC calendar periods (daily, weekly from Monday, monthly,
// total) and reset lazily on the next Admit or Settle. Counters are in memory
// on a single node: a budget database must be served by one gateway until the
// Redis cluster mode lands.
//
// # Patterns
//
// Entries in allow and deny are exact names or globs. The only wildcard is '*',
// which matches any run of bytes including '/' and including empty, so
// "huggingface/*" covers "huggingface/meta-llama/Llama-3.1-8B". This is not
// path.Match: its '*' stops at '/', which would silently under-deny. '?', '[' and
// '\' are literal. Matching is case-sensitive.
//
// # D5
//
// allow checks only the name the caller requested (a slug, an alias or a
// glob), so the targets behind an allowed alias need no entry. deny is
// absolute and checks every resolved target: denied targets are skipped and,
// when none is left, the request fails with ErrModelDenied.
package policy
