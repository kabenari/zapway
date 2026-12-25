# Fixture provenance: anthropic

**Every fixture here is hand-written from the documented Anthropic Messages
API. None was recorded from api.anthropic.com**, because no Anthropic
credential is available to the executing agent.

- `request` and `upstream` were written by hand with synthetic prompts and
  made-up ids (`msg_synthetic_1`, `toolu_synthetic_1`, `req_synthetic_1`,
  `claude-test-model`). Signatures and redacted data are short synthetic
  base64 strings, not real ones.
- `expect` was generated with
  `go test ./providers/anthropic -run 'TestConformance$' -update` and read
  line by line against the mapping tables in the WI-21 plan.
- They prove the adapter parses what the documentation describes. They do not
  prove what the live service sends today. The details most likely to drift are
  the `usage` fields on `message_start` and `message_delta` (cumulative output
  tokens, cache counters) and the event ordering of thinking and tool blocks.
- Re-record them with `scripts/record -provider anthropic` once a key is
  available, and change the rows below to **recorded** with the date. The
  opt-in `make live-anthropic` check exercises the real service meanwhile.

| Fixture | Kind | Provenance |
|---|---|---|
| `chat_basic` | chat | hand-written |
| `chat_system_and_turns` | chat | hand-written |
| `chat_thinking_blocks` | chat | hand-written |
| `chat_stop_reasons` | chat | hand-written |
| `stream_basic` | stream | hand-written |
| `stream_thinking` | stream | hand-written |
| `stream_midstream_abort` | stream | hand-written |
| `stream_error_frame_mid` | stream | hand-written |
| `stream_error_frame_first` | stream | hand-written |
| `tools_call` | tools | hand-written |
| `tools_stream` | tools (stream) | hand-written |
| `tools_result_turn` | tools | hand-written |
| `usage_cache` | usage | hand-written |
| `usage_stream` | usage (stream) | hand-written |
| `error_400` | error | hand-written |
| `error_401` | error | hand-written |
| `error_403` | error | hand-written |
| `error_429_retry_after` | error | hand-written |
| `error_500` | error | hand-written |
| `error_529_overloaded` | error | hand-written |
| `error_html_502` | error | hand-written |
