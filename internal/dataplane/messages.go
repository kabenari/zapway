package dataplane

// The translator of /v1/messages, for targets that do not take a Messages body.
// It sees only requests TranslationUnsafe calls safe. Thinking settings, cache
// hints and top_k have no portable canonical form and are dropped, as is
// reasoning in replies: unsigned thinking could not be replayed to Claude.

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
)

type messagesTranslator struct{}

var _ surfaceTranslator = messagesTranslator{}

var errUntranslatable = errors.New("the request cannot be translated")

type msgSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
	URL       string `json:"url"`
}

type msgBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	Source    *msgSource      `json:"source"`
}

// blocks reads a "content" or "system" value: null, a string or blocks.
func blocks(raw json.RawMessage) ([]msgBlock, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, errUntranslatable
		}
		return []msgBlock{{Type: "text", Text: s}}, nil
	}
	var out []msgBlock
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errUntranslatable
	}
	return out, nil
}

// Request implements surfaceTranslator.
func (messagesTranslator) Request(body []byte) (*canonical.ChatRequest, error) {
	var in struct {
		Model     string          `json:"model"`
		System    json.RawMessage `json:"system"`
		MaxTokens *int            `json:"max_tokens"`
		Messages  []struct {
			Role    canonical.Role  `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Temperature   *float64 `json:"temperature"`
		TopP          *float64 `json:"top_p"`
		StopSequences []string `json:"stop_sequences"`
		Tools         []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"input_schema"`
		} `json:"tools"`
		ToolChoice *struct {
			Type            string `json:"type"`
			Name            string `json:"name"`
			DisableParallel bool   `json:"disable_parallel_tool_use"`
		} `json:"tool_choice"`
		OutputConfig struct {
			Format *struct {
				Type   string          `json:"type"`
				Schema json.RawMessage `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, errUntranslatable
	}
	out := &canonical.ChatRequest{Model: in.Model, MaxTokens: in.MaxTokens, Temperature: in.Temperature, TopP: in.TopP, Stop: in.StopSequences}

	sys, err := blocks(in.System)
	if err != nil {
		return nil, err
	}
	var texts []string
	for _, b := range sys {
		if b.Type != "text" {
			return nil, errUntranslatable
		}
		texts = append(texts, b.Text)
	}
	if len(texts) > 0 {
		out.Messages = append(out.Messages, canonical.Message{Role: canonical.RoleSystem, Content: canonical.TextContent(strings.Join(texts, "\n\n"))})
	}

	for _, m := range in.Messages {
		if !slices.Contains([]canonical.Role{canonical.RoleUser, canonical.RoleAssistant, canonical.RoleSystem}, m.Role) {
			return nil, errUntranslatable
		}
		bs, err := blocks(m.Content)
		if err != nil {
			return nil, err
		}
		msg := canonical.Message{Role: m.Role}
		flush := func() {
			if len(msg.Content.Parts) > 0 || len(msg.ToolCalls) > 0 {
				out.Messages = append(out.Messages, msg)
			}
			msg = canonical.Message{Role: m.Role}
		}
		for _, b := range bs {
			switch b.Type {
			case "text":
				msg.Content.Parts = append(msg.Content.Parts, canonical.ContentPart{Type: "text", Text: b.Text})
			case "image":
				url, err := imageURL(b.Source)
				if err != nil {
					return nil, err
				}
				msg.Content.Parts = append(msg.Content.Parts, canonical.ContentPart{Type: "image_url", ImageURL: &canonical.ImageURL{URL: url}})
			case "thinking": // unsigned, or the request would be unsafe
			case "tool_use":
				args := string(b.Input)
				if args == "" {
					args = "{}"
				}
				msg.ToolCalls = append(msg.ToolCalls, canonical.ToolCall{ID: b.ID, Type: "function",
					Function: canonical.ToolCallFunction{Name: b.Name, Arguments: args}})
			case "tool_result":
				flush()
				result, err := blocks(b.Content)
				if err != nil {
					return nil, err
				}
				var parts []string
				for _, r := range result {
					if r.Type != "text" {
						return nil, errUntranslatable
					}
					parts = append(parts, r.Text)
				}
				out.Messages = append(out.Messages, canonical.Message{Role: canonical.RoleTool, ToolCallID: b.ToolUseID,
					Content: canonical.TextContent(strings.Join(parts, "\n"))})
			default:
				return nil, errUntranslatable
			}
		}
		flush()
	}

	for _, t := range in.Tools {
		out.Tools = append(out.Tools, canonical.Tool{Type: "function",
			Function: canonical.ToolFunction{Name: t.Name, Description: t.Description, Parameters: t.InputSchema}})
	}
	if tc := in.ToolChoice; tc != nil {
		var choice any
		switch tc.Type {
		case "auto", "none":
			choice = tc.Type
		case "any":
			choice = "required"
		case "tool":
			choice = map[string]any{"type": "function", "function": map[string]string{"name": tc.Name}}
		default:
			return nil, errUntranslatable
		}
		if out.ToolChoice, err = json.Marshal(choice); err != nil {
			return nil, errUntranslatable
		}
		if tc.DisableParallel {
			out.Extra = canonical.Extra{"parallel_tool_calls": json.RawMessage("false")}
		}
	}
	if f := in.OutputConfig.Format; f != nil {
		if f.Type != "json_schema" {
			return nil, errUntranslatable
		}
		if out.ResponseFormat, err = json.Marshal(map[string]any{"type": "json_schema",
			"json_schema": map[string]any{"name": "response", "schema": f.Schema, "strict": true}}); err != nil {
			return nil, errUntranslatable
		}
	}
	return out, nil
}

func imageURL(s *msgSource) (string, error) {
	switch {
	case s != nil && s.Type == "base64":
		return "data:" + s.MediaType + ";base64," + s.Data, nil
	case s != nil && s.Type == "url":
		return s.URL, nil
	}
	return "", errUntranslatable
}

type msgUsage struct {
	InputTokens   int `json:"input_tokens"`
	OutputTokens  int `json:"output_tokens"`
	CacheRead     int `json:"cache_read_input_tokens"`
	CacheCreation int `json:"cache_creation_input_tokens"`
}

// messagesUsage splits the canonical prompt count, which includes cache reads
// and writes, the way Messages reports it.
func messagesUsage(u canonical.Usage) msgUsage {
	return msgUsage{
		InputTokens:  max(u.PromptTokens-u.CachedTokens-u.CacheCreationTokens, 0),
		OutputTokens: u.CompletionTokens, CacheRead: u.CachedTokens, CacheCreation: u.CacheCreationTokens,
	}
}

func stopReason(r canonical.FinishReason) string {
	switch r {
	case canonical.FinishLength:
		return "max_tokens"
	case canonical.FinishToolCalls:
		return "tool_use"
	case canonical.FinishContentFilter:
		return "refusal"
	}
	return "end_turn"
}

// message is the Messages reply envelope; content holds ready block values.
func message(model, id string, content []any, stop *string, u msgUsage) map[string]any {
	return map[string]any{"id": id, "type": "message", "role": "assistant", "model": model,
		"content": content, "stop_reason": stop, "stop_sequence": nil, "usage": u}
}

// Response implements surfaceTranslator.
func (messagesTranslator) Response(model, id string, resp *canonical.ChatResponse, usage canonical.Usage) ([]byte, error) {
	if len(resp.Choices) == 0 {
		return nil, errors.New("reply has no choices")
	}
	ch := resp.Choices[0]
	content := []any{}
	if text := ch.Message.Content.Text(); text != "" {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	for _, tc := range ch.Message.ToolCalls {
		args := json.RawMessage(tc.Function.Arguments)
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		content = append(content, map[string]any{"type": "tool_use", "id": tc.ID, "name": tc.Function.Name, "input": args})
	}
	stop := stopReason(ch.FinishReason)
	// Arguments that are not JSON fail here.
	return json.Marshal(message(model, id, content, &stop, messagesUsage(usage)))
}

// messagesStream writes the Anthropic event sequence. One content block is open
// at a time.
type messagesStream struct {
	model, id string
	out       []byte
	started   bool
	blocks    int    // blocks opened so far
	open      string // type of the open block, "" for none
	tool      int    // canonical index of the open tool call
	finish    canonical.FinishReason
}

// Stream implements surfaceTranslator.
func (messagesTranslator) Stream(model, id string) surfaceStream {
	return &messagesStream{model: model, id: id}
}

func (s *messagesStream) emit(name string, data map[string]any) error {
	data["type"] = name
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	s.out = append(append(append(append(s.out, "event: "+name+"\ndata: "...), b...), '\n'), '\n')
	return nil
}

func (s *messagesStream) start() error {
	if s.started {
		return nil
	}
	s.started = true
	return s.emit("message_start", map[string]any{"message": message(s.model, s.id, []any{}, nil, msgUsage{})})
}

func (s *messagesStream) closeBlock() error {
	if s.open == "" {
		return nil
	}
	s.open = ""
	return s.emit("content_block_stop", map[string]any{"index": s.blocks - 1})
}

func (s *messagesStream) openBlock(typ string, block map[string]any) error {
	if err := s.closeBlock(); err != nil {
		return err
	}
	s.open = typ
	block["type"] = typ
	s.blocks++
	return s.emit("content_block_start", map[string]any{"index": s.blocks - 1, "content_block": block})
}

func (s *messagesStream) delta(d map[string]any) error {
	return s.emit("content_block_delta", map[string]any{"index": s.blocks - 1, "delta": d})
}

// Event implements surfaceStream.
func (s *messagesStream) Event(ev canonical.Event) ([]byte, error) {
	s.out = s.out[:0]
	if ev.Choice != 0 {
		return nil, nil
	}
	switch ev.Type {
	case canonical.EventStart:
		return s.done(s.start())
	case canonical.EventFinish:
		s.finish = ev.FinishReason
	case canonical.EventDelta:
		d := ev.Delta
		if d.Text == "" && d.ToolCall == nil {
			return nil, nil
		}
		if err := s.start(); err != nil {
			return nil, err
		}
		if d.Text != "" {
			if s.open != "text" {
				if err := s.openBlock("text", map[string]any{"text": ""}); err != nil {
					return nil, err
				}
			}
			if err := s.delta(map[string]any{"type": "text_delta", "text": d.Text}); err != nil {
				return nil, err
			}
		}
		if tc := d.ToolCall; tc != nil {
			if s.open != "tool_use" || tc.Index != s.tool {
				// A later fragment of a closed call has no block to go to.
				if tc.Name == "" {
					return nil, errors.New("interleaved tool call fragments")
				}
				s.tool = tc.Index
				if err := s.openBlock("tool_use", map[string]any{"id": tc.ID, "name": tc.Name, "input": map[string]any{}}); err != nil {
					return nil, err
				}
			}
			if tc.Arguments != "" {
				return s.done(s.delta(map[string]any{"type": "input_json_delta", "partial_json": tc.Arguments}))
			}
		}
		return s.out, nil
	}
	return nil, nil
}

func (s *messagesStream) done(err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	return s.out, nil
}

// End implements surfaceStream.
func (s *messagesStream) End(usage canonical.Usage) ([]byte, error) {
	s.out = s.out[:0]
	if err := errors.Join(s.start(), s.closeBlock()); err != nil {
		return nil, err
	}
	if err := s.emit("message_delta", map[string]any{
		"delta": map[string]any{"stop_reason": stopReason(s.finish), "stop_sequence": nil},
		"usage": messagesUsage(usage),
	}); err != nil {
		return nil, err
	}
	return s.done(s.emit("message_stop", map[string]any{}))
}
