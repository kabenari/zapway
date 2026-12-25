// Package openaicompat is the shared adapter for servers that speak the OpenAI
// Chat Completions API: OpenAI itself, Ollama, vLLM, LM Studio, llama.cpp, Groq,
// Together and many others. It also is the generic "openai-compatible" provider
// type, whose base URL the admin sets.
//
// # Embedding
//
// A concrete provider supplies Options and calls New:
//
//	func New() provider.Provider {
//	    return openaicompat.New(openaicompat.Options{
//	        Manifest:       manifest(),
//	        MaxTokensParam: openaicompat.ParamMaxCompletionTokens,
//	    })
//	}
//
// # What is translated
//
// Requests: the canonical extensions that OpenAI-style servers reject are
// removed (reasoning blocks, cache-control hints, citations, the reasoning
// config, which becomes reasoning_effort), the output limit is written to the
// one field the server understands, and streams ask for usage through
// stream_options.include_usage. Responses: nested usage details are flattened,
// reasoning_content and reasoning become a thinking block, and error replies
// are normalised to *gwerr.Error. The caller's request is never mutated.
//
// # Registration side effect
//
// Importing this package, for any reason, registers the "openai-compatible"
// type, because register.go calls provider.Register from init. A package that
// only wants the base to build another provider gets that registration too.
// Registration is once per process, so there is no duplicate.
package openaicompat
