# Fixture provenance: openai

**Every fixture here is hand-written from the documented OpenAI Chat
Completions API. None was recorded from api.openai.com**, because no OpenAI
credential is available to the executing agent.

- `request` and `upstream` were written by hand with synthetic prompts and made-up
  ids (`chatcmpl-synthetic-1`, `call_synthetic_1`, `test-model`).
- `expect` was generated with
  `go test ./providers/openai -run 'TestConformance$' -update` and reviewed by hand.
- Eleven of the twelve files are identical in `request` and `upstream` to the
  same-named files in `providers/openaicompat/testdata`; only
  `error_429_insufficient_quota` is specific to this folder.
- They prove the adapter parses what the documentation describes. The
  `usage_cache_reasoning` shape (nested `prompt_tokens_details` and
  `completion_tokens_details`) is the most likely to drift from real output.
- Re-record them with `scripts/record -provider openai` once a key is available,
  and change the rows below to **recorded** with the date.

| Fixture | Kind | Provenance |
|---|---|---|
| `chat_basic` | chat | hand-written |
| `stream_basic` | stream | hand-written |
| `tools_call` | tools | hand-written |
| `tools_stream` | tools (stream) | hand-written |
| `usage_cache_reasoning` | usage | hand-written |
| `usage_stream` | usage (stream) | hand-written |
| `error_401` | error | hand-written |
| `error_429_insufficient_quota` | error | hand-written |
| `error_429_retry_after` | error | hand-written |
| `error_400_context_length` | error | hand-written |
| `error_500` | error | hand-written |
| `error_503_retry_after` | error | hand-written |

The Audio and Decisions fixtures (`speech_basic`, `transcription_basic`, `decision_basic`
where present) are also hand-written from the official documentation, never
recorded.
