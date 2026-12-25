// Package canonical defines the gateway's internal request, response and
// stream-event types, plus the content view that guardrails and cache keys read.
//
// The canonical form is the OpenAI Chat Completions schema extended with
// reasoning/thinking blocks, cache-control hints, citations and a provider
// passthrough "extra" bag (spec: Provider plugin system, Canonical format).
// It is not a wire format: adapters decide what to send upstream.
//
// The content view (ViewFromChat, ViewFromBody and friends) reduces a
// conversation to role plus text parts. It works the same on a canonical
// request and on a native /v1/messages or /v1/responses body, so the
// translated and native paths behave identically (spec D1).
//
// Everything here is pure data and pure functions: no I/O, no database access,
// no global mutable state, and no imports outside the standard library. Types
// that carry message text redact themselves in slog and fmt output.
//
// Out of scope: provider contract and errors (WI-6), wire/SSE parsing (WI-7),
// full Messages and Responses schemas and translators (WI-31 to WI-33),
// cache key hashing (WI-36) and applying guardrail edits (WI-37).
package canonical
