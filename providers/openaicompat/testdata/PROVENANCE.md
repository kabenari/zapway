# Fixture provenance: openai-compatible

**Every fixture here is hand-written. None was recorded from a live server, and
none has been verified against a live Ollama (or vLLM, Groq, etc.).**

- The `request` and `upstream` parts were written by hand from the documented
  OpenAI Chat Completions shapes (and the Ollama, vLLM and OpenRouter variants
  the plan names). Prompts are synthetic. Ids, timestamps and model names
  (`chatcmpl-synthetic-N`, `1700000000`, `test-model`) are made up.
- The `expect` part was generated with
  `go test ./providers/openaicompat -run 'TestConformance$' -update` and then
  read by hand against the intended result in the table below. Two fixtures
  (`error_string_shape`, `error_toplevel_shape`) also carry a hand-added
  `message_contains`.
- What these fixtures prove: the adapter parses the shapes the docs describe.
  What they do not prove: that a real server emits exactly these shapes. Real
  Ollama output may differ in details such as extra fields, chunk boundaries or
  the 404 error body.
- WI-7's live Ollama verification was **deferred by the reviewer** (no Ollama
  was available to the executing agent). To close it, run `make live-ollama`
  (see `docs/guidelines/providers.md#live-adapter-check`). If it surfaces a
  difference, record the real exchange with `scripts/record` (using the request
  files in `../record/`), scrub it, replace the matching hand-written fixture,
  and change its row here to **recorded** with the server version and date.

Provenance per fixture (all `hand-written` today):

| Fixture | Kind | Provenance | Intended result (checked against `expect`) |
|---|---|---|---|
| `chat_basic` | chat | hand-written | one choice, `stop`, usage present |
| `chat_multi_choice_finish_length` | chat | hand-written | `n=2`; choice 1 finishes `length` |
| `chat_reasoning_content` | chat | hand-written | `reasoning_content` becomes one `thinking` block, content kept, nothing left in `Extra` |
| `stream_basic` | stream | hand-written | `start`, text deltas, `finish stop`, `usage` |
| `stream_reasoning` | stream | hand-written | `reasoning` deltas before text deltas |
| `stream_midstream_abort` | stream | hand-written | events delivered, then a `retryable` `mid_stream` error |
| `stream_error_frame_first` | stream | hand-written | HTTP 200 plus error frame first: error phase `open`, kind `quota`, no events |
| `stream_error_frame_mid` | stream | hand-written | partial events, then a `mid_stream` error |
| `stream_eof_after_finish` | stream | hand-written | no `[DONE]`, clean end after `finish`: all events, then EOF |
| `tools_call` | tools | hand-written | one `tool_calls` choice, arguments are the JSON string |
| `tools_parallel_calls` | tools | hand-written | two calls, order preserved |
| `tools_stream` | tools (stream) | hand-written | argument fragments reassemble |
| `tools_stream_no_index` | tools (stream) | hand-written | calls without `index` are separated by array position |
| `usage_basic` | usage | hand-written | prompt, completion and total tokens |
| `usage_cache_reasoning` | usage | hand-written | `cached_tokens` 64 and `reasoning_tokens` 16 from the nested details |
| `usage_missing_total` | usage | hand-written | total computed as prompt plus completion |
| `usage_stream` | usage (stream) | hand-written | usage taken from a frame with `choices: []` |
| `error_401` | error | hand-written | auth, `invalid_api_key` |
| `error_404_model_not_found` | error | hand-written | bad_request, 404 (the Ollama-style body is a guess) |
| `error_429_retry_after` | error | hand-written | quota, `retry_after_ms: 7000` |
| `error_400_context_length` | error | hand-written | bad_request, code `context_length_exceeded` |
| `error_500` | error | hand-written | retryable |
| `error_503_retry_after` | error | hand-written | retryable, `retry_after_ms: 2000` |
| `error_string_shape` | error | hand-written | `{"error":"..."}` body, message read, kind from status |
| `error_toplevel_shape` | error | hand-written | vLLM-style body, code `400` read |
| `error_html_502` | error | hand-written | retryable, empty code (the unit test asserts the message does not contain the HTML) |

The plan had marked `chat_basic`, `stream_basic`, `tools_call`, `tools_stream`,
`usage_basic` and `error_404_model_not_found` as "recorded (Ollama)". They are
hand-written instead, because no Ollama was available; the table says so.
