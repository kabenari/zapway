// Package router turns a request into an ordered plan of upstream targets and
// runs that plan with retries, per-attempt timeouts, fallback and weighted
// load balancing. It reads only the in-memory config snapshot.
//
// # Config body
//
// A config is a JSON tree. A node is a leaf ("model": "provider/model") or a
// group ("targets" plus "strategy"). The strategy mode is single, fallback,
// loadbalance, roundrobin, headroom or smart. Headroom targets are plain
// models; its strategy may name a "saver" ({"at_percent", "model"}) used once
// the caller's budget use reaches that share. A smart group, at the root or
// in a condition, names 2 to 4 targets (weakest first), each a model or a
// group of another mode, and is narrowed to Input.Smart. No node under a
// smart target may name a saver. The root may also carry "conditions" (an
// ordered list of {if, then}; the first match replaces the root's own
// strategy and targets), "total_timeout_ms" and "stream_idle_timeout_ms". Any
// node may set "retry" and "request_timeout_ms"; both inherit downward and a
// child's retry replaces its parent's as a whole. The root may carry "cache"
// ({"mode": "simple", "ttl_s", "scope"}). "guardrails" and unknown keys are
// ignored.
//
// # Resolution order
//
// The key's own config wins, then an alias named by the request, then the
// request's model as a provider/model slug (split on the first "/" only).
// Targets that are unknown, denied by policy, unsupported or misconfigured are
// skipped; with none left Resolve returns a *NoTargetError.
//
// # Retry and fallback
//
// retry.attempts counts retries after the first try. By default only
// gwerr.KindRetryable is retried; any kind except bad_request falls back.
// loadbalance picks one child by weight and never falls back to a sibling;
// nest it in a fallback group for that. Run returns the moment the attempt
// function returns nil, so nothing is retried or fallen back after the first
// byte has reached the client.
package router
