# Fixture provenance: bedrock

**Every fixture here is hand-written from the documented Bedrock Converse API.
None was recorded from a real Bedrock endpoint**, because no AWS credential is
available to the executing agent.

- `request` and `upstream` were written by hand with synthetic prompts and
  made-up ids (`req-synthetic-1`, `tooluse_synthetic_1`,
  `anthropic.claude-test-v1:0`). Signatures are short synthetic base64 strings.
- The stream fixtures (`upstream.body_base64`) are binary eventstream. Their
  readable sources are `src/*.events.jsonl`, one frame per line. Regenerate the
  bytes with `go run testdata/gen.go` from `providers/bedrock`. The encoder is
  smithy-go's, the same library the adapter decodes with, so the framing (lengths,
  CRCs, headers) is internally consistent. That proves the adapter handles the
  documented framing, not what AWS sends.
- `expect` was generated with
  `go test ./providers/bedrock -run 'TestConformance$' -update` and read line by
  line against the mapping tables in the WI-19 plan. One review catch:
  the first generated `expect` for the two `stream_exception_*` fixtures said
  kind `upstream`. The exception type arrives lowerCamel in the eventstream
  header (`throttlingException`), and the table is UpperCamel; the adapter now
  normalises it and the fixtures expect `quota` and `retryable`.
- The details most likely to drift from the real service are the `metadata`
  usage fields (cache read and write counters) and the reasoning deltas of
  `contentBlockDelta`. The opt-in `make live-bedrock` check exercises the real
  service; it has not been run by the agent (see the plan's Execution log).
- Re-record with `scripts/record` once an account is available (not supported
  yet) and change the rows below to **recorded** with the date.

| Fixture | Kind | Provenance |
|---|---|---|
| `chat_basic` | chat | hand-written |
| `chat_system_and_turns` | chat | hand-written |
| `chat_thinking` | chat | hand-written |
| `stream_basic` | stream | hand-written (`src/stream_basic.events.jsonl`) |
| `stream_thinking` | stream | hand-written (`src/stream_thinking.events.jsonl`) |
| `tools_call` | tools | hand-written |
| `tools_result_turn` | tools | hand-written |
| `tools_stream` | tools | hand-written (`src/tools_stream.events.jsonl`) |
| `usage_cache` | usage | hand-written |
| `usage_stream` | usage | hand-written (`src/usage_stream.events.jsonl`) |
| `error_401_unrecognized_client` | error | hand-written |
| `error_403_access_denied` | error | hand-written |
| `error_429_throttling` | error | hand-written |
| `error_500_internal` | error | hand-written |
| `error_503_unavailable` | error | hand-written |
| `error_html_502` | error | hand-written |
| `stream_exception_first_frame` | error | hand-written (`src/stream_exception_first_frame.events.jsonl`) |
| `stream_exception_mid` | error | hand-written (`src/stream_exception_mid.events.jsonl`) |
| `stream_midstream_abort` | error | hand-written (`src/stream_midstream_abort.events.jsonl`) |
