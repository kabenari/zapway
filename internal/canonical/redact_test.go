package canonical

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const sentinel = "SECRET-PROMPT"

func TestContentViewLogValueOmitsText(t *testing.T) {
	msg := Message{
		Role:    RoleUser,
		Content: Content{Parts: []ContentPart{{Type: "text", Text: sentinel}, {Type: "text", Text: sentinel}}},
	}
	req := ChatRequest{Model: "demo/model-a", Messages: []Message{msg, msg}, Tools: []Tool{{Type: "function"}}}
	resp := ChatResponse{Model: "demo/model-a", Choices: []Choice{{Message: msg}}, Usage: &Usage{TotalTokens: 42}}
	view := ViewFromChat(&req)

	tests := []struct {
		name  string
		value any
		want  []string // counts that must be present
	}{
		{"view", view, []string{"2", "0"}},
		{"view message", view.Messages[0], []string{"user", "2"}},
		{"request", req, []string{"demo/model-a", "2"}},
		{"response", resp, []string{"demo/model-a", "42"}},
		{"message", msg, []string{"user", "2"}},
		{"content", msg.Content, []string{"2"}},
		{"content part", msg.Content.Parts[0], []string{"text"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "v", tt.value)
			slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "v", tt.value)
			fmt.Fprintf(&buf, "%v %+v %s", tt.value, tt.value, tt.value)
			out := buf.String()
			if strings.Contains(out, sentinel) {
				t.Fatalf("output leaks body text: %s", out)
			}
			for _, w := range tt.want {
				if !strings.Contains(out, w) {
					t.Fatalf("output missing %q: %s", w, out)
				}
			}
		})
	}

	t.Run("pointers are redacted too", func(t *testing.T) {
		out := fmt.Sprintf("%v %+v %v", &req, &resp, &msg)
		if strings.Contains(out, sentinel) {
			t.Fatalf("pointer output leaks body text: %s", out)
		}
	})
}
