package anthropic

import "github.com/zapway/zapway/internal/canonical"

// canonical maps Anthropic usage to the canonical counters. Canonical
// CachedTokens is a subset of PromptTokens, whereas Anthropic reports cache
// reads and writes separately from input_tokens, so they are folded in:
//
//	PromptTokens     = input + cache_read + cache_creation
//	CachedTokens     = cache_read
//	CompletionTokens = output
//
// Anthropic does not report thinking tokens separately (they are inside
// output_tokens), so ReasoningTokens stays 0.
func (u wireUsage) canonical() *canonical.Usage {
	prompt := u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	return &canonical.Usage{
		PromptTokens:        prompt,
		CompletionTokens:    u.OutputTokens,
		TotalTokens:         prompt + u.OutputTokens,
		CachedTokens:        u.CacheReadInputTokens,
		CacheCreationTokens: u.CacheCreationInputTokens,
	}
}

// merge keeps the larger of each counter. message_delta usage is cumulative
// for output_tokens and newer replies may repeat the input counters.
func (u wireUsage) merge(o wireUsage) wireUsage {
	return wireUsage{
		InputTokens:              max(u.InputTokens, o.InputTokens),
		OutputTokens:             max(u.OutputTokens, o.OutputTokens),
		CacheCreationInputTokens: max(u.CacheCreationInputTokens, o.CacheCreationInputTokens),
		CacheReadInputTokens:     max(u.CacheReadInputTokens, o.CacheReadInputTokens),
	}
}
