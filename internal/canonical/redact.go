package canonical

import (
	"fmt"
	"log/slog"
)

// Types that carry message text implement slog.LogValuer and fmt.Stringer with
// counts only, so logging or formatting them (%v, %+v) cannot leak bodies.

// LogValue implements slog.LogValuer.
func (r ChatRequest) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("model", r.Model),
		slog.Int("messages", len(r.Messages)),
		slog.Int("tools", len(r.Tools)),
		slog.Bool("stream", r.Stream),
	)
}

// String implements fmt.Stringer without any message text.
func (r ChatRequest) String() string {
	return fmt.Sprintf("ChatRequest{model=%s messages=%d tools=%d stream=%t}", r.Model, len(r.Messages), len(r.Tools), r.Stream)
}

// LogValue implements slog.LogValuer.
func (r ChatResponse) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("model", r.Model),
		slog.Int("choices", len(r.Choices)),
	}
	if r.Usage != nil {
		attrs = append(attrs, slog.Int("total_tokens", r.Usage.TotalTokens))
	}
	return slog.GroupValue(attrs...)
}

// String implements fmt.Stringer without any message text.
func (r ChatResponse) String() string {
	tokens := 0
	if r.Usage != nil {
		tokens = r.Usage.TotalTokens
	}
	return fmt.Sprintf("ChatResponse{model=%s choices=%d total_tokens=%d}", r.Model, len(r.Choices), tokens)
}

// LogValue implements slog.LogValuer.
func (m Message) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("role", string(m.Role)),
		slog.Int("parts", len(m.Content.Parts)),
		slog.Int("tool_calls", len(m.ToolCalls)),
	)
}

// String implements fmt.Stringer without any message text.
func (m Message) String() string {
	return fmt.Sprintf("Message{role=%s parts=%d tool_calls=%d}", m.Role, len(m.Content.Parts), len(m.ToolCalls))
}

// LogValue implements slog.LogValuer.
func (c Content) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("parts", len(c.Parts)))
}

// String implements fmt.Stringer without any text.
func (c Content) String() string { return fmt.Sprintf("Content{parts=%d}", len(c.Parts)) }

// LogValue implements slog.LogValuer.
func (p ContentPart) LogValue() slog.Value {
	return slog.GroupValue(slog.String("type", p.Type))
}

// String implements fmt.Stringer without any text.
func (p ContentPart) String() string { return fmt.Sprintf("ContentPart{type=%s}", p.Type) }

// LogValue implements slog.LogValuer.
func (v ContentView) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int("messages", len(v.Messages)),
		slog.Int("opaque", len(v.Opaque)),
	)
}

// String implements fmt.Stringer without any message text.
func (v ContentView) String() string {
	return fmt.Sprintf("ContentView{messages=%d opaque=%d}", len(v.Messages), len(v.Opaque))
}

// LogValue implements slog.LogValuer.
func (m ViewMessage) LogValue() slog.Value {
	return slog.GroupValue(slog.String("role", string(m.Role)), slog.Int("parts", len(m.Parts)))
}

// String implements fmt.Stringer without any message text.
func (m ViewMessage) String() string {
	return fmt.Sprintf("ViewMessage{role=%s parts=%d}", m.Role, len(m.Parts))
}
