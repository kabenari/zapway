package canonical

import "testing"

func benchView(b *testing.B, s Surface, file string) {
	body := mustRead(b, file)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := ViewFromBody(s, body); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkViewFromBodyMessages(b *testing.B) {
	benchView(b, SurfaceMessages, "convo_messages.json")
}

func BenchmarkViewFromBodyResponses(b *testing.B) {
	benchView(b, SurfaceResponses, "convo_responses.json")
}

func BenchmarkViewFromBodyChat(b *testing.B) {
	benchView(b, SurfaceChatCompletions, "convo_chat.json")
}
