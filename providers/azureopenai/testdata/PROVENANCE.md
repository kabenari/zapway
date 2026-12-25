# Fixture provenance: azure-openai

**Every fixture here is hand-written from the documented Azure OpenAI Chat
Completions API. None was recorded from a real Azure resource**, because no Azure
credential is available to the executing agent.

- `request` and `upstream` were written by hand with synthetic prompts and made-up
  ids (`chatcmpl-synthetic-1`, `call_synthetic_1`, deployment `gpt4o-synthetic`).
- `expect` was generated with
  `go test ./providers/azureopenai -run 'TestConformance$' -update` and reviewed by
  hand against the intended behaviour (error kinds from `gwerr.FromStatus`, the
  `Retry-After` and `retry-after-ms` headers, `content_filter` as a finish reason
  and as a 400).
- The same fixtures replay in all three auth modes (`TestConformance`,
  `TestConformanceEntraClientSecret`, `TestConformanceEntraManagedIdentity`). They
  assert the exact path and `body_model` but never an auth header; header
  behaviour is covered by the unit tests in `providers/internal/azure`.
- They prove the adapter parses what the documentation describes. The Azure
  specific shapes most likely to drift from real output are the `prompt_filter_results`
  first stream chunk, `content_filter_results` on choices, the string `"429"` error
  code, and the `retry-after-ms` header.
- Re-record them with `scripts/record` once an Azure resource is available, and
  change the rows below to **recorded** with the date.

| Fixture | Kind | Provenance |
|---|---|---|
| `chat_basic` | chat | hand-written |
| `chat_multi_choice_finish_length` | chat | hand-written |
| `chat_content_filter_finish` | chat | hand-written |
| `stream_basic` | stream | hand-written |
| `stream_prompt_filter_first_chunk` | stream | hand-written |
| `stream_midstream_abort` | stream | hand-written |
| `stream_error_frame_mid` | stream | hand-written |
| `tools_call` | tools | hand-written |
| `tools_stream` | tools (stream) | hand-written |
| `usage_cache_reasoning` | usage | hand-written |
| `usage_stream` | usage (stream) | hand-written |
| `error_400_content_filter` | error | hand-written |
| `error_401` | error | hand-written |
| `error_404_deployment_not_found` | error | hand-written |
| `error_429_retry_after` | error | hand-written |
| `error_429_retry_after_ms` | error | hand-written |
| `error_500` | error | hand-written |
| `error_503_retry_after` | error | hand-written |
