# Fixture provenance: gemini

**Every fixture here is hand-written from the documented Gemini API reference
(`generateContent` and `streamGenerateContent`). None was recorded from
generativelanguage.googleapis.com**, because no Gemini credential is available
to the executing agent.

- `request` and `upstream` were written by hand with synthetic prompts and
  made-up ids (`resp_synthetic_1`, `gemini-test-001`). Thought signatures are
  short synthetic strings, not real ones.
- `expect` was generated with
  `go test ./providers/gemini -run 'TestConformance$' -update` and read line by
  line against the mapping tables in the WI-21 plan.
- They prove the adapter parses what the documentation describes. They do not
  prove what the live service sends today. The details most likely to drift are:
  - the `usageMetadata` counters (`thoughtsTokenCount`, `toolUsePromptTokenCount`,
    `cachedContentTokenCount`) and whether they are cumulative on every stream
    frame;
  - whether `responseId` and `modelVersion` appear on every stream frame;
  - where `thoughtSignature` appears (on a thought part, a text part or a
    `functionCall` part) and how it is split across stream frames;
  - the exact `error.status` and `error.details` Google returns for an invalid
    key (documented as `400 INVALID_ARGUMENT` with reason `API_KEY_INVALID`).
- Re-record them with `scripts/record -provider gemini` once a key is
  available, and change the rows below to **recorded** with the date. The
  opt-in live check (`make live-gemini`, which runs `TestLiveGemini` with
  `ZW_LIVE_GEMINI=1`) exercises the real service meanwhile.

| Fixture | Kind | Provenance |
|---|---|---|
| `chat_basic` | chat | hand-written |
| `chat_system_instruction` | chat | hand-written |
| `chat_multi_candidate` | chat | hand-written |
| `chat_finish_safety` | chat | hand-written |
| `chat_blocked_prompt` | chat | hand-written |
| `chat_thought_signature` | chat | hand-written |
| `stream_basic` | stream | hand-written |
| `stream_thinking` | stream | hand-written |
| `stream_midstream_abort` | stream | hand-written |
| `stream_error_frame_mid` | stream | hand-written |
| `tools_call` | tools | hand-written |
| `tools_stream` | tools (stream) | hand-written |
| `tools_result_turn` | tools | hand-written |
| `usage_cached_thinking` | usage | hand-written |
| `usage_stream` | usage (stream) | hand-written |
| `error_400_invalid_key` | error | hand-written |
| `error_401` | error | hand-written |
| `error_403` | error | hand-written |
| `error_429_retry_after` | error | hand-written |
| `error_500` | error | hand-written |
| `error_503` | error | hand-written |

The Decisions fixtures (`speech_basic`, `transcription_basic`, `decision_basic`
where present) are also hand-written from the official documentation, never
recorded.
