package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// minThinkingBudget is the smallest thinking budget Anthropic accepts.
const minThinkingBudget = 1024

// effortBudgets maps a reasoning effort to a thinking budget in tokens. The
// figures are this adapter's choice; revisit them as models change.
var effortBudgets = map[string]int{"low": 1024, "medium": 4096, "high": 16384}

type wireRequest struct {
	Model         string          `json:"model"`
	MaxTokens     int             `json:"max_tokens"`
	System        []wireBlock     `json:"system,omitempty"`
	Messages      []wireMessage   `json:"messages"`
	Stream        bool            `json:"stream,omitempty"`
	Temperature   *float64        `json:"temperature,omitempty"`
	TopP          *float64        `json:"top_p,omitempty"`
	TopK          *int            `json:"top_k,omitempty"`
	StopSequences []string        `json:"stop_sequences,omitempty"`
	Metadata      *wireMetadata   `json:"metadata,omitempty"`
	Tools         []wireTool      `json:"tools,omitempty"`
	ToolChoice    *wireToolChoice `json:"tool_choice,omitempty"`
	Thinking      *wireThinking   `json:"thinking,omitempty"`
}

type wireMetadata struct {
	UserID string `json:"user_id"`
}

type wireMessage struct {
	Role    string      `json:"role"`
	Content []wireBlock `json:"content"`
}

// wireBlock is a content block of any type; the fields in use depend on Type.
type wireBlock struct {
	Type         string          `json:"type"`
	Text         string          `json:"text,omitempty"`
	Thinking     *string         `json:"thinking,omitempty"`
	Signature    string          `json:"signature,omitempty"`
	Data         string          `json:"data,omitempty"`
	ID           string          `json:"id,omitempty"`
	Name         string          `json:"name,omitempty"`
	Input        json.RawMessage `json:"input,omitempty"`
	ToolUseID    string          `json:"tool_use_id,omitempty"`
	Content      []wireBlock     `json:"content,omitempty"`
	Source       *wireSource     `json:"source,omitempty"`
	CacheControl *wireCache      `json:"cache_control,omitempty"`
}

type wireSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type wireCache struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

type wireTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type wireToolChoice struct {
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
}

type wireThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens"`
}

func badRequest(format string, args ...any) error {
	return gwerr.New(gwerr.KindBadRequest, 0, "", fmt.Sprintf(format, args...))
}

// buildRequest returns the JSON body for one /v1/messages call. It reads req
// and allocates new structures; it never mutates req.
func buildRequest(req *canonical.ChatRequest, stream bool, s settings) ([]byte, error) {
	if req.N != nil && *req.N > 1 {
		return nil, badRequest("anthropic returns one choice: n must not exceed 1")
	}
	if rf := bytes.TrimSpace(req.ResponseFormat); len(rf) > 0 && !bytes.Equal(rf, []byte("null")) {
		var t struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(rf, &t)
		if t.Type != "text" {
			return nil, badRequest("response_format is not supported by the anthropic adapter")
		}
	}

	w := wireRequest{
		Model:       req.Model,
		MaxTokens:   s.DefaultMaxTokens,
		Stream:      stream,
		Temperature: req.Temperature,
		TopP:        req.TopP,
	}
	if l := req.OutputLimit(); l != nil {
		w.MaxTokens = *l
	}
	if w.MaxTokens < 1 {
		return nil, badRequest("max_tokens must be at least 1")
	}
	if len(req.Stop) > 0 {
		w.StopSequences = append([]string(nil), req.Stop...)
	}
	if req.User != "" {
		w.Metadata = &wireMetadata{UserID: req.User}
	}
	if raw, ok := req.Extra["top_k"]; ok {
		var k int
		if err := json.Unmarshal(raw, &k); err != nil {
			return nil, badRequest("top_k must be an integer")
		}
		w.TopK = &k
	}

	var err error
	if w.System, w.Messages, err = buildMessages(req.Messages); err != nil {
		return nil, err
	}
	if w.Tools, err = buildTools(req.Tools); err != nil {
		return nil, err
	}
	if w.ToolChoice, err = buildToolChoice(req.ToolChoice); err != nil {
		return nil, err
	}
	if w.Thinking, err = buildThinking(req.Reasoning, w.MaxTokens); err != nil {
		return nil, err
	}
	b, err := json.Marshal(w)
	if err != nil {
		return nil, gwerr.Wrap(gwerr.KindBadRequest, fmt.Errorf("encode request: %w", err))
	}
	return b, nil
}

func buildMessages(msgs []canonical.Message) (system []wireBlock, out []wireMessage, err error) {
	for i, m := range msgs {
		switch m.Role {
		case canonical.RoleSystem, canonical.RoleDeveloper:
			blocks, perr := partsToBlocks(m.Content.Parts, false)
			if perr != nil {
				return nil, nil, perr
			}
			system = append(system, blocks...)
		case canonical.RoleUser:
			blocks, perr := partsToBlocks(m.Content.Parts, true)
			if perr != nil {
				return nil, nil, perr
			}
			out = appendTurn(out, "user", blocks)
		case canonical.RoleTool:
			if m.ToolCallID == "" {
				return nil, nil, badRequest("messages[%d]: tool message needs tool_call_id", i)
			}
			content, perr := partsToBlocks(m.Content.Parts, true)
			if perr != nil {
				return nil, nil, perr
			}
			out = appendTurn(out, "user", []wireBlock{{Type: "tool_result", ToolUseID: m.ToolCallID, Content: content}})
		case canonical.RoleAssistant:
			blocks, perr := assistantBlocks(m)
			if perr != nil {
				return nil, nil, perr
			}
			out = appendTurn(out, "assistant", blocks)
		default:
			return nil, nil, badRequest("messages[%d]: unsupported role %q", i, m.Role)
		}
	}
	for i, m := range out {
		if len(m.Content) == 0 {
			return nil, nil, badRequest("turn %d has no content", i)
		}
	}
	return system, out, nil
}

// appendTurn adds blocks to the last turn when it has the same role, and opens
// a new turn otherwise. tool_result blocks are kept ahead of other blocks in a
// user turn, which the API requires.
func appendTurn(turns []wireMessage, role string, blocks []wireBlock) []wireMessage {
	if len(blocks) == 0 {
		return turns
	}
	if n := len(turns); n == 0 || turns[n-1].Role != role {
		return append(turns, wireMessage{Role: role, Content: blocks})
	}
	last := &turns[len(turns)-1]
	for _, b := range blocks {
		if b.Type != "tool_result" {
			last.Content = append(last.Content, b)
			continue
		}
		pos := 0
		for pos < len(last.Content) && last.Content[pos].Type == "tool_result" {
			pos++
		}
		last.Content = append(last.Content, wireBlock{})
		copy(last.Content[pos+1:], last.Content[pos:])
		last.Content[pos] = b
	}
	return turns
}

func assistantBlocks(m canonical.Message) ([]wireBlock, error) {
	var blocks []wireBlock
	for _, r := range m.Reasoning {
		switch r.Type {
		case "thinking":
			if r.Signature == "" {
				continue // unsigned thinking (another provider's) is rejected upstream
			}
			text := r.Text
			blocks = append(blocks, wireBlock{Type: "thinking", Thinking: &text, Signature: r.Signature})
		case "redacted_thinking":
			if r.Data != "" {
				blocks = append(blocks, wireBlock{Type: "redacted_thinking", Data: r.Data})
			}
		}
	}
	text, err := partsToBlocks(m.Content.Parts, false)
	if err != nil {
		return nil, err
	}
	blocks = append(blocks, text...)
	for _, tc := range m.ToolCalls {
		input, err := toolInput(tc.Function.Arguments)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, wireBlock{Type: "tool_use", ID: tc.ID, Name: tc.Function.Name, Input: input})
	}
	return blocks, nil
}

// toolInput parses a tool call's JSON arguments into the object Anthropic wants.
func toolInput(args string) (json.RawMessage, error) {
	args = strings.TrimSpace(args)
	if args == "" {
		return json.RawMessage("{}"), nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(args)); err != nil || buf.Bytes()[0] != '{' {
		return nil, badRequest("tool call arguments must be a JSON object")
	}
	return buf.Bytes(), nil
}

// partsToBlocks maps content parts to blocks. Images are accepted only when
// images is true.
func partsToBlocks(parts []canonical.ContentPart, images bool) ([]wireBlock, error) {
	var out []wireBlock
	for _, p := range parts {
		switch p.Type {
		case "text":
			if p.Text == "" {
				continue // Anthropic rejects empty text blocks
			}
			b := wireBlock{Type: "text", Text: p.Text}
			if p.CacheControl != nil {
				b.CacheControl = &wireCache{Type: p.CacheControl.Type, TTL: p.CacheControl.TTL}
			}
			out = append(out, b)
		case "image_url":
			if !images || p.ImageURL == nil {
				return nil, badRequest("image content is not allowed here")
			}
			src, err := imageSource(p.ImageURL.URL)
			if err != nil {
				return nil, err
			}
			b := wireBlock{Type: "image", Source: src}
			if p.CacheControl != nil {
				b.CacheControl = &wireCache{Type: p.CacheControl.Type, TTL: p.CacheControl.TTL}
			}
			out = append(out, b)
		default:
			return nil, badRequest("unsupported content part type %q", p.Type)
		}
	}
	return out, nil
}

func imageSource(u string) (*wireSource, error) {
	if rest, ok := strings.CutPrefix(u, "data:"); ok {
		meta, data, ok := strings.Cut(rest, ",")
		mime, enc, _ := strings.Cut(meta, ";")
		if !ok || enc != "base64" || mime == "" || data == "" {
			return nil, badRequest("image data URL must be data:<mime>;base64,<payload>")
		}
		return &wireSource{Type: "base64", MediaType: mime, Data: data}, nil
	}
	if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
		return &wireSource{Type: "url", URL: u}, nil
	}
	return nil, badRequest("image URL must be a data URL or an http(s) URL")
}

func buildTools(tools []canonical.Tool) ([]wireTool, error) {
	var out []wireTool
	for i, t := range tools {
		if t.Type != "function" {
			return nil, badRequest("tools[%d]: unsupported tool type %q", i, t.Type)
		}
		schema := t.Function.Parameters
		if len(bytes.TrimSpace(schema)) == 0 || bytes.Equal(bytes.TrimSpace(schema), []byte("null")) {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		out = append(out, wireTool{Name: t.Function.Name, Description: t.Function.Description, InputSchema: schema})
	}
	return out, nil
}

func buildToolChoice(raw json.RawMessage) (*wireToolChoice, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "auto":
			return &wireToolChoice{Type: "auto"}, nil
		case "none":
			return &wireToolChoice{Type: "none"}, nil
		case "required":
			return &wireToolChoice{Type: "any"}, nil
		}
		return nil, badRequest("unsupported tool_choice %q", s)
	}
	var o struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &o); err != nil || o.Type != "function" || o.Function.Name == "" {
		return nil, badRequest("unsupported tool_choice shape")
	}
	return &wireToolChoice{Type: "tool", Name: o.Function.Name}, nil
}

func buildThinking(r *canonical.ReasoningConfig, maxTokens int) (*wireThinking, error) {
	if r == nil {
		return nil, nil
	}
	budget := 0
	switch {
	case r.BudgetTokens != nil:
		budget = *r.BudgetTokens
	case r.Effort == "":
		return nil, nil
	default:
		b, ok := effortBudgets[r.Effort]
		if !ok {
			return nil, badRequest("unsupported reasoning effort %q", r.Effort)
		}
		budget = b
	}
	if budget < minThinkingBudget {
		return nil, badRequest("thinking budget must be at least %d tokens", minThinkingBudget)
	}
	if budget >= maxTokens {
		return nil, badRequest("thinking budget (%d) must be below max_tokens (%d)", budget, maxTokens)
	}
	return &wireThinking{Type: "enabled", BudgetTokens: budget}, nil
}
