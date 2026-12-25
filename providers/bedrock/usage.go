package bedrock

import "github.com/zapway/zapway/internal/canonical"

// converseUsage is the Converse / ConverseStream usage object. inputTokens
// excludes cache reads and writes, like Anthropic's input_tokens.
type converseUsage struct {
	InputTokens           int `json:"inputTokens"`
	OutputTokens          int `json:"outputTokens"`
	TotalTokens           int `json:"totalTokens"`
	CacheReadInputTokens  int `json:"cacheReadInputTokens"`
	CacheWriteInputTokens int `json:"cacheWriteInputTokens"`
}

// canonical folds the cache counters into the prompt, because canonical
// CachedTokens is a subset of PromptTokens:
//
//	PromptTokens        = input + cacheRead + cacheWrite
//	CachedTokens        = cacheRead
//	CacheCreationTokens = cacheWrite
//	CompletionTokens    = output
//
// ReasoningTokens stays 0: Bedrock does not report thinking tokens separately.
func (u converseUsage) canonical() *canonical.Usage {
	return foldUsage(u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheWriteInputTokens)
}

// anthropicUsage is the usage object of an InvokeModel Anthropic body.
type anthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

func (u anthropicUsage) canonical() *canonical.Usage {
	return foldUsage(u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens)
}

// merge keeps the larger of each counter: message_delta usage is cumulative.
func (u anthropicUsage) merge(o anthropicUsage) anthropicUsage {
	return anthropicUsage{
		InputTokens:              max(u.InputTokens, o.InputTokens),
		OutputTokens:             max(u.OutputTokens, o.OutputTokens),
		CacheCreationInputTokens: max(u.CacheCreationInputTokens, o.CacheCreationInputTokens),
		CacheReadInputTokens:     max(u.CacheReadInputTokens, o.CacheReadInputTokens),
	}
}

func foldUsage(input, output, cacheRead, cacheWrite int) *canonical.Usage {
	prompt := input + cacheRead + cacheWrite
	return &canonical.Usage{
		PromptTokens:        prompt,
		CompletionTokens:    output,
		TotalTokens:         prompt + output,
		CachedTokens:        cacheRead,
		CacheCreationTokens: cacheWrite,
	}
}
