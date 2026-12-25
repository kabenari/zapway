package bedrock

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// Reasoning effort budgets, in thinking tokens. Canonical effort has no Bedrock
// equivalent, so these are a documented choice.
var effortBudgets = map[string]int{"low": 2048, "medium": 8192, "high": 16384}

const minThinkingBudget = 1024

// emptyToolResult stands in for a tool result with no text, which Converse rejects.
const emptyToolResult = "(empty)"

type cvRequest struct {
	System                       []cvBlock       `json:"system,omitempty"`
	Messages                     []cvMessage     `json:"messages"`
	InferenceConfig              *cvInference    `json:"inferenceConfig,omitempty"`
	ToolConfig                   *cvToolConfig   `json:"toolConfig,omitempty"`
	AdditionalModelRequestFields json.RawMessage `json:"additionalModelRequestFields,omitempty"`
}

type cvMessage struct {
	Role    string    `json:"role"`
	Content []cvBlock `json:"content"`
}

// cvBlock is one content block; exactly one field is set. The same shape is
// used for system blocks (text or cachePoint only).
type cvBlock struct {
	Text             string        `json:"text,omitempty"`
	Image            *cvImage      `json:"image,omitempty"`
	ToolUse          *cvToolUse    `json:"toolUse,omitempty"`
	ToolResult       *cvToolResult `json:"toolResult,omitempty"`
	ReasoningContent *cvReasoning  `json:"reasoningContent,omitempty"`
	CachePoint       *cvCachePoint `json:"cachePoint,omitempty"`
}

type cvCachePoint struct {
	Type string `json:"type"`
}

type cvImage struct {
	Format string        `json:"format"`
	Source cvImageSource `json:"source"`
}

type cvImageSource struct {
	Bytes string `json:"bytes"` // base64
}

type cvToolUse struct {
	ToolUseID string          `json:"toolUseId"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
}

type cvToolResult struct {
	ToolUseID string    `json:"toolUseId"`
	Content   []cvBlock `json:"content"`
}

type cvReasoning struct {
	ReasoningText   *cvReasoningText `json:"reasoningText,omitempty"`
	RedactedContent string           `json:"redactedContent,omitempty"` // base64
}

type cvReasoningText struct {
	Text      string `json:"text"`
	Signature string `json:"signature,omitempty"`
}

type cvInference struct {
	MaxTokens     *int     `json:"maxTokens,omitempty"`
	Temperature   *float64 `json:"temperature,omitempty"`
	TopP          *float64 `json:"topP,omitempty"`
	StopSequences []string `json:"stopSequences,omitempty"`
}

type cvToolConfig struct {
	Tools      []cvTool        `json:"tools"`
	ToolChoice json.RawMessage `json:"toolChoice,omitempty"`
}

type cvTool struct {
	ToolSpec cvToolSpec `json:"toolSpec"`
}

type cvToolSpec struct {
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	InputSchema cvInputSchema `json:"inputSchema"`
}

type cvInputSchema struct {
	JSON json.RawMessage `json:"json"`
}

func badRequest(code, format string, args ...any) error {
	return gwerr.New(gwerr.KindBadRequest, 0, code, fmt.Sprintf(format, args...))
}

// buildConverse returns the JSON body for one Converse or ConverseStream call.
// It reads req and allocates new structures; it never mutates req.
func buildConverse(req *canonical.ChatRequest) ([]byte, error) {
	if req.N != nil && *req.N > 1 {
		return nil, badRequest("", "bedrock returns one choice: n must not exceed 1")
	}
	if rf := bytes.TrimSpace(req.ResponseFormat); len(rf) > 0 && !bytes.Equal(rf, []byte("null")) {
		var t struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(rf, &t)
		if t.Type != "text" {
			return nil, badRequest("", "response_format is not supported by the bedrock adapter")
		}
	}
	var w cvRequest
	var err error
	if w.System, w.Messages, err = buildConverseMessages(req.Messages); err != nil {
		return nil, err
	}
	inf := cvInference{MaxTokens: req.OutputLimit(), Temperature: req.Temperature, TopP: req.TopP}
	if len(req.Stop) > 0 {
		inf.StopSequences = append([]string(nil), req.Stop...)
	}
	if inf.MaxTokens != nil && *inf.MaxTokens < 1 {
		return nil, badRequest("", "max_tokens must be at least 1")
	}
	if inf.MaxTokens != nil || inf.Temperature != nil || inf.TopP != nil || inf.StopSequences != nil {
		w.InferenceConfig = &inf
	}
	if w.ToolConfig, err = buildToolConfig(req.Tools, req.ToolChoice); err != nil {
		return nil, err
	}
	if w.AdditionalModelRequestFields, err = buildAdditionalFields(req); err != nil {
		return nil, err
	}
	b, err := json.Marshal(w)
	if err != nil {
		return nil, gwerr.Wrap(gwerr.KindBadRequest, fmt.Errorf("encode request: %w", err))
	}
	return b, nil
}

func buildConverseMessages(msgs []canonical.Message) (system []cvBlock, out []cvMessage, err error) {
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
				return nil, nil, badRequest("", "messages[%d]: tool message needs tool_call_id", i)
			}
			content, perr := partsToBlocks(m.Content.Parts, false)
			if perr != nil {
				return nil, nil, perr
			}
			if !slicesHasText(content) {
				content = []cvBlock{{Text: emptyToolResult}}
			}
			out = appendTurn(out, "user", []cvBlock{{ToolResult: &cvToolResult{ToolUseID: m.ToolCallID, Content: content}}})
		case canonical.RoleAssistant:
			blocks, perr := assistantBlocks(m)
			if perr != nil {
				return nil, nil, perr
			}
			out = appendTurn(out, "assistant", blocks)
		default:
			return nil, nil, badRequest("", "messages[%d]: unsupported role %q", i, m.Role)
		}
	}
	for i, m := range out {
		if len(m.Content) == 0 {
			return nil, nil, badRequest("", "turn %d has no content", i)
		}
	}
	return system, out, nil
}

func slicesHasText(bs []cvBlock) bool {
	for _, b := range bs {
		if b.Text != "" {
			return true
		}
	}
	return false
}

// appendTurn adds blocks to the last turn when it has the same role, and opens
// a new turn otherwise. toolResult blocks stay ahead of other blocks in a user
// turn.
func appendTurn(turns []cvMessage, role string, blocks []cvBlock) []cvMessage {
	if len(blocks) == 0 {
		return turns
	}
	if n := len(turns); n == 0 || turns[n-1].Role != role {
		return append(turns, cvMessage{Role: role, Content: blocks})
	}
	last := &turns[len(turns)-1]
	for _, b := range blocks {
		if b.ToolResult == nil {
			last.Content = append(last.Content, b)
			continue
		}
		pos := 0
		for pos < len(last.Content) && last.Content[pos].ToolResult != nil {
			pos++
		}
		last.Content = append(last.Content, cvBlock{})
		copy(last.Content[pos+1:], last.Content[pos:])
		last.Content[pos] = b
	}
	return turns
}

func assistantBlocks(m canonical.Message) ([]cvBlock, error) {
	var blocks []cvBlock
	for _, r := range m.Reasoning {
		switch r.Type {
		case "thinking":
			if r.Signature == "" {
				continue // unsigned thinking (another provider's) is rejected upstream
			}
			blocks = append(blocks, cvBlock{ReasoningContent: &cvReasoning{ReasoningText: &cvReasoningText{Text: r.Text, Signature: r.Signature}}})
		case "redacted_thinking":
			if r.Data != "" {
				blocks = append(blocks, cvBlock{ReasoningContent: &cvReasoning{RedactedContent: r.Data}})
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
		blocks = append(blocks, cvBlock{ToolUse: &cvToolUse{ToolUseID: tc.ID, Name: tc.Function.Name, Input: input}})
	}
	return blocks, nil
}

// toolInput parses a tool call's JSON arguments into the object Converse wants.
func toolInput(args string) (json.RawMessage, error) {
	args = strings.TrimSpace(args)
	if args == "" {
		return json.RawMessage("{}"), nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(args)); err != nil || buf.Bytes()[0] != '{' {
		return nil, badRequest("", "tool call arguments must be a JSON object")
	}
	return buf.Bytes(), nil
}

// partsToBlocks maps content parts to blocks. Images are accepted only when
// images is true. A cache_control hint becomes a cachePoint block after the part.
func partsToBlocks(parts []canonical.ContentPart, images bool) ([]cvBlock, error) {
	var out []cvBlock
	for _, p := range parts {
		switch p.Type {
		case "text":
			if p.Text == "" {
				continue // Converse rejects blank text blocks
			}
			out = append(out, cvBlock{Text: p.Text})
		case "image_url":
			if !images || p.ImageURL == nil {
				return nil, badRequest("", "image content is not allowed here")
			}
			img, err := imageBlock(p.ImageURL.URL)
			if err != nil {
				return nil, err
			}
			out = append(out, cvBlock{Image: img})
		default:
			return nil, badRequest("", "unsupported content part type %q", p.Type)
		}
		if p.CacheControl != nil {
			out = append(out, cvBlock{CachePoint: &cvCachePoint{Type: "default"}})
		}
	}
	return out, nil
}

var imageFormats = map[string]string{
	"image/png": "png", "image/jpeg": "jpeg", "image/jpg": "jpeg", "image/gif": "gif", "image/webp": "webp",
}

func imageBlock(u string) (*cvImage, error) {
	rest, ok := strings.CutPrefix(u, "data:")
	if !ok {
		if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
			return nil, badRequest("unsupported_image_url", "bedrock Converse takes image bytes, not URLs: send a data URL")
		}
		return nil, badRequest("", "image URL must be a data URL")
	}
	meta, data, ok := strings.Cut(rest, ",")
	mime, enc, _ := strings.Cut(meta, ";")
	if !ok || enc != "base64" || mime == "" || data == "" {
		return nil, badRequest("", "image data URL must be data:<mime>;base64,<payload>")
	}
	format, known := imageFormats[strings.ToLower(mime)]
	if !known {
		return nil, badRequest("", "unsupported image type %q", mime)
	}
	return &cvImage{Format: format, Source: cvImageSource{Bytes: data}}, nil
}

func buildToolConfig(tools []canonical.Tool, rawChoice json.RawMessage) (*cvToolConfig, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	choice, none, err := buildToolChoice(rawChoice)
	if err != nil {
		return nil, err
	}
	if none {
		return nil, nil
	}
	cfg := &cvToolConfig{ToolChoice: choice}
	for i, t := range tools {
		if t.Type != "function" {
			return nil, badRequest("", "tools[%d]: unsupported tool type %q", i, t.Type)
		}
		schema := bytes.TrimSpace(t.Function.Parameters)
		if len(schema) == 0 || bytes.Equal(schema, []byte("null")) {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		cfg.Tools = append(cfg.Tools, cvTool{ToolSpec: cvToolSpec{
			Name: t.Function.Name, Description: t.Function.Description, InputSchema: cvInputSchema{JSON: schema},
		}})
	}
	return cfg, nil
}

// buildToolChoice maps tool_choice. none reports "tool_choice: none", for which
// the whole toolConfig is omitted.
func buildToolChoice(raw json.RawMessage) (choice json.RawMessage, none bool, err error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, false, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "auto":
			return json.RawMessage(`{"auto":{}}`), false, nil
		case "none":
			return nil, true, nil
		case "required":
			return json.RawMessage(`{"any":{}}`), false, nil
		}
		return nil, false, badRequest("", "unsupported tool_choice %q", s)
	}
	var o struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &o); err != nil || o.Type != "function" || o.Function.Name == "" {
		return nil, false, badRequest("", "unsupported tool_choice shape")
	}
	b, _ := json.Marshal(map[string]map[string]string{"tool": {"name": o.Function.Name}})
	return b, false, nil
}

// buildAdditionalFields merges the caller's Extra["additionalModelRequestFields"]
// with the thinking configuration derived from req.Reasoning. An explicit
// "thinking" key in the passthrough wins.
func buildAdditionalFields(req *canonical.ChatRequest) (json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	if raw, ok := req.Extra["additionalModelRequestFields"]; ok && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			return nil, badRequest("", "additionalModelRequestFields must be a JSON object")
		}
	}
	budget, err := thinkingBudget(req)
	if err != nil {
		return nil, err
	}
	if budget > 0 {
		if _, set := fields["thinking"]; !set {
			th, _ := json.Marshal(map[string]any{"type": "enabled", "budget_tokens": budget})
			fields["thinking"] = th
		}
	}
	if len(fields) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return nil, badRequest("", "additionalModelRequestFields cannot be encoded")
	}
	return b, nil
}

// thinkingBudget returns the thinking budget, or 0 when reasoning is not asked for.
func thinkingBudget(req *canonical.ChatRequest) (int, error) {
	r := req.Reasoning
	if r == nil {
		return 0, nil
	}
	budget := 0
	switch {
	case r.BudgetTokens != nil:
		budget = *r.BudgetTokens
	case r.Effort == "":
		return 0, nil
	default:
		b, ok := effortBudgets[r.Effort]
		if !ok {
			return 0, badRequest("", "unsupported reasoning effort %q", r.Effort)
		}
		budget = b
	}
	if !strings.Contains(req.Model, "anthropic.") {
		return 0, badRequest("reasoning_unsupported", "reasoning is only supported for Anthropic models on bedrock")
	}
	if budget < minThinkingBudget {
		return 0, badRequest("", "thinking budget must be at least %d tokens", minThinkingBudget)
	}
	if l := req.OutputLimit(); l != nil && budget >= *l {
		return 0, badRequest("", "thinking budget (%d) must be below max_tokens (%d)", budget, *l)
	}
	return budget, nil
}
