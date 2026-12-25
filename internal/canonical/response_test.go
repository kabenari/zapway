package canonical

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestChatResponseRoundTrip(t *testing.T) {
	in := ChatResponse{
		ID: "chatcmpl-1", Object: "chat.completion", Created: 1700000000, Model: "demo/model-a",
		Choices: []Choice{{Index: 0, Message: Message{Role: RoleAssistant, Content: TextContent("hi")}, FinishReason: FinishContentFilter}},
		Usage: &Usage{
			PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15,
			CachedTokens: 4, CacheCreationTokens: 2, ReasoningTokens: 3,
		},
		SystemFingerprint: "fp_1",
		Extra:             Extra{"service_tier": json.RawMessage(`"default"`)},
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var back ChatResponse
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, back) {
		t.Fatalf("round trip mismatch\n in: %+v\nout: %+v\njson: %s", in, back, b)
	}
}
