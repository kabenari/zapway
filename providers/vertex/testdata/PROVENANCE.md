# Provenance of the Vertex fixtures

**Every fixture in this directory is hand-written. None was recorded.** No
Google credential was available when WI-20 was implemented, so the shapes come
from the documented Vertex AI API (Gemini `generateContent` /
`streamGenerateContent`, and Anthropic-on-Vertex `rawPredict` /
`streamRawPredict`). All ids, tokens and text are synthetic.

| Fixture | Origin | Shape taken from |
|---|---|---|
| `chat_gemini_*`, `usage_gemini_cached_thinking` | hand-written | `generateContent` reply, as in `providers/gemini` fixtures |
| `stream_gemini_*` | hand-written | `streamGenerateContent?alt=sse` frames |
| `tools_gemini_*` | hand-written | `functionCall` / `functionResponse` parts |
| `chat_claude_*`, `usage_claude_*` | hand-written | Anthropic Messages reply as returned by `rawPredict` |
| `stream_claude_*`, `tools_claude_*` | hand-written | Anthropic SSE events as returned by `streamRawPredict` |
| `error_*` | hand-written | Google error object `{"error":{"code","message","status"}}` |
| `error_html_502` | hand-written | a proxy HTML page, to prove the body is never echoed |
| `stream_gemini_error_frame_mid`, `stream_claude_error_frame_first`, `stream_midstream_abort` | hand-written | error frames and truncation |

The shapes most likely to drift from the real service are the Claude
`rawPredict` error bodies (Google shape versus Anthropic shape) and the stream
error frames. `make live-vertex` is the check against a real project. Replace a
fixture with a scrubbed recording when one is available and record it here.
