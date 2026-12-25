# Adding a provider

A provider is one folder, one PR. You should not need to touch core code.

```
providers/<id>/
  manifest.yaml     id, display name, auth modes + fields, capabilities, docs URL
  adapter.go        implements provider.Provider (+ optional capability interfaces)
  adapter_test.go   runs the conformance suite
  testdata/*.json   recorded, scrubbed fixtures
```

1. **Pick the base.** About 60% of providers are OpenAI-compatible: embed
   `providers/openaicompat` and override base URL, auth and error mapping only.
   The extension point is `openaicompat.Options`:

   ```go
   func New() provider.Provider {
       return openaicompat.New(openaicompat.Options{
           Manifest:       manifest(),                          // required; its id is the registry type
           MaxTokensParam: openaicompat.ParamMaxCompletionTokens, // default output-limit field; zero is max_tokens
           ErrorMapper:    mapMyErrors,                          // optional; nil means openaicompat.DefaultMapError
       })
   }
   ```

   `providers/openai` is the reference. Note that importing `openaicompat`
   also registers the generic `openai-compatible` type (see its package doc).

   Two more optional `Options` hooks cover endpoints that speak the OpenAI wire
   format with a different URL shape or non-Bearer auth (both nil by default,
   which keeps `/chat/completions` and `Authorization: Bearer <secret>`):

   ```go
   ChatPath:  func(model string) string { ... }                                      // path plus optional raw query, per call
   Authorize: func(ctx context.Context, h http.Header, cred provider.Credential) error // sets auth headers, may fetch a token
   ```

   `Authorize` runs once per upstream attempt. A `*gwerr.Error` it returns is
   used as is, a context error stays unclassified, and any other error becomes
   `upstream`. `providers/internal/azure` is the reference user of both.
2. **Write the manifest.** Each auth mode is a named variant with its own fields;
   the UI renders the form from it. Mark secret fields `secret: true`. The shape
   is `id`, `name`, `capabilities` (must include `chat`), and `auth_modes`, a
   list of `{id, name, fields: [{name, label, type, required, secret, ...}]}`
   whose first entry is the default. Unknown keys are rejected. A multi-part
   secret (for example an access key id plus secret) is encoded into the single
   credential value as **one JSON object keyed by the mode's secret field
   names** (Bedrock `access_key`: `{"access_key_id","secret_access_key",
   "session_token"?}`). The adapter parses it strictly: unknown keys and missing
   required parts fail with `KindAuth`, code `invalid_credential`, and a fixed
   message that never echoes the value. Every field in the blob is marked
   `secret: true`. A mode that relies on ambient identity has no secret field and
   the adapter never calls `Pick` for it.
3. **Implement the contract** in `pkg/provider` (`Manifest`, `Init`, `Chat`,
   `ChatStream`, `MapError`, `ListModels`). `ListModels` returns
   `provider.ErrNotSupported` when the provider has no model discovery.
   `Init` makes no network calls. A failure known from the status line or
   headers is returned by `ChatStream` itself, never from the stream, because
   fallback is only allowed before the first byte. Return a `nil` error
   interface on success, never a nil `*gwerr.Error`. Optional capabilities
   (`Embedder`, `Responder`, `MessagesNative`, `ResponsesNative`,
   `ConnectionTester`, ...) are detected by type assertion; implement only what
   the provider supports. `ConnectionTester.TestConnection` verifies credentials
   without a chat call and returns the resolved identity (no secret) for the
   admin "Test connection" button.
   **Embeddings.** A provider that serves `/v1/embeddings` implements
   `provider.Embedder` and lists `embeddings` in its manifest `capabilities`;
   the conformance check `capabilities_match_interfaces` fails when the two
   disagree. OpenAI-compatible adapters take the path from
   `Options.EmbeddingsPath` (default `/embeddings`); Azure types set
   `Spec.EmbeddingsPath`, and a nil value keeps the type chat-only. `Embed`
   must not mutate its request and forwards vectors as raw JSON.
4. **Native passthrough (D1).** If the provider natively speaks `/v1/messages`
   or `/v1/responses`, implement the native interface: forward the body, rewrite
   only `model`, auth and headers, and parse the stream only for usage.
   When only some upstream models are native, also implement
   `provider.NativeModelFilter` (Vertex and Bedrock serve Claude only).
5. **Map errors** to `gwerr` kinds so the router can retry and fall back correctly.
6. **Register** in `init()` and add a blank import in `providers/all/all.go`.
7. **Record fixtures** and run `go test ./providers/<id>/... -run Conformance`.
8. **Add a smoke entry** in `scripts/smoke/providers.sh` keyed on the env vars
   your provider needs.
9. **Add prices** for its models to `configs/pricing.yaml`.

A provider that passes conformance is shown as "verified" in the UI.

## Fixtures

The adapter test is one call:

```go
func TestConformance(t *testing.T) {
    conformance.Run(t, conformance.Suite{Factory: newAdapter}) // reads ./testdata
}
```

One fixture per file in `testdata/`; the file name without `.json` equals `name`.

```json
{
  "name": "error_429",
  "kind": "error",            // chat | stream | tools | error | usage
  "call": "stream",           // optional: "chat" (default) or "stream"; kind stream implies stream
  "request": { "model": "m", "messages": [{"role": "user", "content": "..."}] },
  "upstream": { "status": 429, "headers": {"Retry-After": "7"}, "body": {}, "body_text": "", "abort_after_body": false },
  "check": { "method": "POST", "path": "/v1/chat", "headers_present": ["Content-Type"], "body_model": "m" },
  "expect": { "response": {}, "events": [], "usage": {}, "error": {"kind": "quota", "status": 429, "retry_after_ms": 7000, "phase": "open"} }
}
```

`upstream.body` is a JSON reply, `body_text` raw bytes (SSE). `abort_after_body`
drops the connection after the body to model a mid-stream failure; the matching
`expect.error.phase` is `mid_stream` and `expect.events` lists what arrived
first. The set must cover chat, stream (if the manifest has it), tools (if it
has it), usage, and errors with status 401, 429 and one at or above 500.

Write only `request` and `upstream` by hand. Generate `expect` with
`go test ./providers/<id>/... -run Conformance -update`, then read every
generated `expect` against what the provider should do and review the diff.
`-update` is declared by `pkg/provider/conformance`; a provider test package
must not declare its own flag of that name (the test binary would panic).
Fixtures must be scrubbed: the harness fails any fixture containing key-,
token-, PEM- or email-shaped strings.

### Recorded versus hand-written

Each `testdata/` folder carries a `PROVENANCE.md` with one row per fixture,
saying whether it was **recorded** (from which server and version, on which
date) or **hand-written** from the documented API shape. A hand-written fixture
proves the adapter parses what the docs describe, not that a real server sends
it, so it is never described as recorded. When a fixture is later re-recorded
with `scripts/record`, change its row.

## Live adapter check

Conformance is offline. A provider whose adapter should also be tried against a
real server adds an opt-in Go test that **skips unless an environment variable
turns it on**, never matches `Conformance`, and so is never run by `make test`
or `make conformance`. For `openai-compatible` it is `TestLiveOllama`:

```sh
# needs `ollama serve` running and the model pulled (`ollama pull llama3.2`)
make live-ollama OLLAMA_URL=http://localhost:11434 OLLAMA_MODEL=llama3.2

# the same thing without make; add ZW_LIVE_OLLAMA_TOOLS=1 for a tool-capable model
ZW_LIVE_OLLAMA=1 OLLAMA_URL=http://localhost:11434 OLLAMA_MODEL=llama3.2 \
  go test -race -count=1 -run LiveOllama -v ./providers/openaicompat/
```

Expect `--- PASS: TestLiveOllama` with the `chat`, `stream`, `unknown_model`,
`list_models` and `cancel` subtests passing. A `SKIP` is not verification. The
test uses synthetic prompts and logs no bodies.

The native adapters follow the same pattern. `TestLiveAnthropic` and
`TestLiveGemini` skip unless `ZW_LIVE_ANTHROPIC=1` or `ZW_LIVE_GEMINI=1`, read
the key from `ANTHROPIC_API_KEY` or `GEMINI_API_KEY` and the model from
`ANTHROPIC_MODEL` or `GEMINI_MODEL`, and run `chat`, `stream`, `tools`,
`bad_key` and `cancel` subtests:

```sh
ANTHROPIC_API_KEY=... make live-anthropic ANTHROPIC_MODEL=claude-haiku-5-5
GEMINI_API_KEY=...    make live-gemini    GEMINI_MODEL=gemini-2.5-flash
```

Azure OpenAI and Azure AI Foundry follow the same pattern with three auth
modes each: `TestLiveAzureOpenAI` and `TestLiveAzureFoundry` skip unless
`ZW_LIVE_AZURE_OPENAI=1` or `ZW_LIVE_AZURE_FOUNDRY=1`, read
`AZURE_OPENAI_ENDPOINT`/`_API_KEY`/`_DEPLOYMENT` or
`AZURE_FOUNDRY_ENDPOINT`/`_API_KEY`/`_MODEL`, and run `chat`, `stream`, `tools`,
`bad_key` and `cancel`. `entra_client_secret` runs when `AZURE_TENANT_ID`,
`AZURE_CLIENT_ID` and `AZURE_CLIENT_SECRET` are set; `entra_managed_identity`
runs only with `ZW_LIVE_AZURE_MI=1` on an Azure host.

```sh
AZURE_OPENAI_ENDPOINT=https://<resource>.openai.azure.com AZURE_OPENAI_API_KEY=... \
  AZURE_OPENAI_DEPLOYMENT=<deployment> make live-azure-openai
AZURE_FOUNDRY_ENDPOINT=... AZURE_FOUNDRY_API_KEY=... AZURE_FOUNDRY_MODEL=... make live-azure-foundry
```

AWS Bedrock uses the default credential chain, so `TestLiveBedrock` skips unless
`ZW_LIVE_BEDROCK=1`, reads `AWS_REGION` and `BEDROCK_MODEL`, and runs
`test_connection` (logs `identity=arn:aws:...` and fails if it is empty), `chat`,
`stream`, `tools`, `bad_credentials` and `cancel`. `messages_invoke` runs with
`ZW_LIVE_BEDROCK_CLAUDE=1` and a Claude model id; `assume_role` runs when
`BEDROCK_ROLE_ARN` is set. `bad_credentials` uses the `access_key` mode with a
deliberately invalid key.

```sh
AWS_REGION=us-east-1 BEDROCK_MODEL=<model id> make live-bedrock
```

Google Vertex AI uses ADC by default, so `TestLiveVertex` skips unless
`ZW_LIVE_VERTEX=1`, reads `VERTEX_PROJECT`, `VERTEX_REGION` and `VERTEX_MODEL`
(a Gemini id), and runs `test_connection` (logs `identity=<email>` and fails if
it is empty), `chat`, `stream`, `tools`, `bad_credentials` and `cancel`.
`claude_chat` and `claude_messages_native` run when `VERTEX_CLAUDE_MODEL` is
set, `service_account_key` when `VERTEX_SA_KEY_FILE` points at a key file, and
`impersonation` when `VERTEX_IMPERSONATE_SA` is set. `bad_credentials` uses the
key mode with a deliberately invalid key.

```sh
VERTEX_PROJECT=<project> VERTEX_REGION=us-central1 VERTEX_MODEL=gemini-2.5-flash make live-vertex
```

## Shared helpers

Adapters stay self-contained, so a provider change touches only
`providers/<id>/`. The shared pieces live under `providers/internal/`. Go's
`internal` rule keeps them inside the `providers/` subtree, so out-of-tree
plugins cannot depend on them and the public contract does not grow.

- `providers/internal/sse`: a stdlib-only SSE frame reader (event name plus
  joined data lines).
- `providers/internal/azure`: the wrapper behind `azure-openai` and
  `azure-foundry`. It owns the Azure URL shape, the API-key and Entra ID auth
  modes (`azidentity`, with tokens cached by the SDK) and the Azure retry
  headers, on top of `openaicompat`. A new Azure-hosted type is a `Spec` and a
  manifest.
- `providers/gemini/codec.go` and `providers/anthropic/codec.go`: thin exported
  wrappers over those adapters' translators, for `providers/vertex`, which
  serves the same wire formats. They are not part of the plugin contract.
  Importing `providers/vertex` therefore also registers `gemini` and
  `anthropic`.

## Credentials

- Prefer ambient identity (IAM role, ADC, managed identity) in production docs.
- Static secrets are encrypted at rest and never returned by the API.
- Cache cloud access tokens per provider and refresh before expiry.
