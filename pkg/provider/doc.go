// Package provider is the public provider plugin contract.
//
// A provider adapter implements Provider, describes itself with a Manifest
// loaded from manifest.yaml, and registers a Factory from init():
//
//	func init() { provider.Register(func() provider.Provider { return &adapter{} }) }
//
// # Rules every adapter follows
//
//   - Init is called once and makes no network calls. After Init, every method
//     is safe for concurrent use.
//   - Chat and ChatStream never mutate their request; the router shares it
//     across fallback attempts.
//   - Failures are *gwerr.Error. The router decides on gwerr.Kind only.
//   - Fallback and retry are only allowed before the first byte reaches the
//     client, so every failure knowable from the response status and headers
//     is returned by ChatStream itself. Later failures come from Stream.Next.
//   - Credentials arrive through a CredentialPool as secrets.Secret values.
//     Never log them, never put them in an error, never log request or
//     response bodies or Authorization headers.
//   - BaseURL is admin-set. Never accept a caller-supplied host.
//   - Optional capabilities (MessagesNative, ResponsesNative) are detected by
//     type assertion; implement only what the upstream supports.
//
// # Conformance
//
// Package conformance replays recorded fixtures against an adapter. A
// provider that passes is "verified". See docs/guidelines/providers.md.
package provider
