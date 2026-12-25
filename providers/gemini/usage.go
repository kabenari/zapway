package gemini

import "github.com/zapway/zapway/internal/canonical"

// wireUsage is Gemini's usageMetadata.
type wireUsage struct {
	PromptTokenCount        int `json:"promptTokenCount"`
	CachedContentTokenCount int `json:"cachedContentTokenCount"`
	CandidatesTokenCount    int `json:"candidatesTokenCount"`
	ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
	ToolUsePromptTokenCount int `json:"toolUsePromptTokenCount"`
	TotalTokenCount         int `json:"totalTokenCount"`
}

// canonical maps usageMetadata to the canonical counters:
//
//	PromptTokens     = promptTokenCount + toolUsePromptTokenCount (already includes cached tokens)
//	CachedTokens     = cachedContentTokenCount
//	ReasoningTokens  = thoughtsTokenCount
//	CompletionTokens = candidatesTokenCount + thoughtsTokenCount (thinking is billed as output)
//	TotalTokens      = totalTokenCount, else prompt + completion
func (u wireUsage) canonical() *canonical.Usage {
	prompt := u.PromptTokenCount + u.ToolUsePromptTokenCount
	completion := u.CandidatesTokenCount + u.ThoughtsTokenCount
	total := u.TotalTokenCount
	if total == 0 {
		total = prompt + completion
	}
	return &canonical.Usage{
		PromptTokens:     prompt,
		CompletionTokens: completion,
		TotalTokens:      total,
		CachedTokens:     u.CachedContentTokenCount,
		ReasoningTokens:  u.ThoughtsTokenCount,
	}
}
