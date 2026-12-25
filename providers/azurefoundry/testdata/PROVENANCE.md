# Fixture provenance: azure-foundry

**Every fixture here is hand-written from the documented Azure AI model
inference Chat Completions shape. None was recorded from a real Foundry
endpoint**, because no Azure credential is available to the executing agent.

- `request` and `upstream` were written by hand with synthetic prompts and made-up
  ids (`chatcmpl-synthetic-1`, `call_synthetic_1`, model `model-synthetic`).
- `expect` was generated with
  `go test ./providers/azurefoundry -run 'TestConformance$' -update` and reviewed by
  hand against the intended behaviour.
- The same fixtures replay in all three auth modes. They assert the exact path
  (`/chat/completions`, the base URL carries any `/models` prefix) and `body_model`,
  never an auth header.
- The endpoint shape, the `api-key` versus `Authorization: Bearer` key header and
  whether a Foundry endpoint accepts `stream_options.include_usage` were not
  verified against Microsoft's current documentation or a live endpoint (plan
  Risks 3 and 10). The live check (`make live-azure-foundry`) is what settles them.
- Re-record them with `scripts/record` once a Foundry endpoint is available, and
  change the rows below to **recorded** with the date.

| Fixture | Kind | Provenance |
|---|---|---|
| `chat_basic` | chat | hand-written |
| `stream_basic` | stream | hand-written |
| `stream_midstream_abort` | stream | hand-written |
| `tools_call` | tools | hand-written |
| `tools_stream` | tools (stream) | hand-written |
| `usage_basic` | usage | hand-written |
| `usage_stream` | usage (stream) | hand-written |
| `error_400` | error | hand-written |
| `error_401` | error | hand-written |
| `error_404_unknown_model` | error | hand-written |
| `error_429_retry_after` | error | hand-written |
| `error_500` | error | hand-written |
