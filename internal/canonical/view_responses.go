package canonical

import (
	"encoding/json"
	"errors"
)

var errNotStringOrArray = errors.New("content must be a string or an array")

// responsesBody is the slice of an OpenAI Responses request the view reads.
// Every other field (previous_response_id, store, ...) is ignored.
type responsesBody struct {
	Instructions json.RawMessage `json:"instructions"`
	Input        json.RawMessage `json:"input"`
}

// responsesItem is the slice of an input or output item the view reads.
type responsesItem struct {
	Type    string          `json:"type"`
	Role    Role            `json:"role"`
	Content json.RawMessage `json:"content"`
	Output  json.RawMessage `json:"output"` // function_call_output payload
}

func viewFromResponsesBody(body []byte) (ContentView, error) {
	var in responsesBody
	if err := decodeObject(body, &in); err != nil {
		return ContentView{}, err
	}
	var b viewBuilder
	if rawKind(in.Instructions) != 'n' {
		if rawKind(in.Instructions) != 's' {
			return ContentView{}, shapeErr(errors.New("instructions must be a string"))
		}
		s, err := rawString(in.Instructions)
		if err != nil {
			return ContentView{}, err
		}
		if s != "" {
			b.emit(RoleSystem, []string{s})
		}
	}
	switch rawKind(in.Input) {
	case 'n':
	case 's':
		s, err := rawString(in.Input)
		if err != nil {
			return ContentView{}, err
		}
		if s != "" {
			b.emit(RoleUser, []string{s})
		}
	case 'a':
		items, err := rawArray(in.Input)
		if err != nil {
			return ContentView{}, err
		}
		for _, it := range items {
			if err := b.responsesItem(it, RoleUser); err != nil {
				return ContentView{}, err
			}
		}
	default:
		return ContentView{}, shapeErr(errors.New("input must be a string or an array"))
	}
	return b.v, nil
}

func viewFromResponsesResponseBody(body []byte) (ContentView, error) {
	var in struct {
		Output json.RawMessage `json:"output"`
	}
	if err := decodeObject(body, &in); err != nil {
		return ContentView{}, err
	}
	var b viewBuilder
	switch rawKind(in.Output) {
	case 'n':
	case 'a':
		items, err := rawArray(in.Output)
		if err != nil {
			return ContentView{}, err
		}
		for _, it := range items {
			if err := b.responsesItem(it, RoleAssistant); err != nil {
				return ContentView{}, err
			}
		}
	default:
		return ContentView{}, shapeErr(errors.New("output must be an array"))
	}
	return b.v, nil
}

// responsesItem handles one input/output item. An item with a role (and no
// other type, or type "message") is a message; function_call_output is a tool
// message; everything else is opaque.
func (b *viewBuilder) responsesItem(raw json.RawMessage, defaultRole Role) error {
	var it responsesItem
	if err := decodeBlock(raw, &it); err != nil {
		return err
	}
	switch {
	case it.Type == "function_call_output":
		text, err := b.responsesParts(it.Output)
		if err != nil {
			return err
		}
		b.emit(RoleTool, text)
	case it.Type == "message" || (it.Type == "" && it.Role != ""):
		role := it.Role
		if role == "" {
			role = defaultRole
		}
		text, err := b.responsesParts(it.Content)
		if err != nil {
			return err
		}
		b.emit(role, text)
	default:
		b.opaque(it.Type)
	}
	return nil
}

// responsesParts returns the text of a message content or tool output: a
// string, or an array of parts where input_text, output_text and text are text
// and everything else is opaque.
func (b *viewBuilder) responsesParts(raw json.RawMessage) ([]string, error) {
	switch rawKind(raw) {
	case 'n':
		return nil, nil
	case 's':
		s, err := rawString(raw)
		if err != nil || s == "" {
			return nil, err
		}
		return []string{s}, nil
	case 'a':
	default:
		return nil, shapeErr(errNotStringOrArray)
	}
	parts, err := rawArray(raw)
	if err != nil {
		return nil, err
	}
	var text []string
	for _, rp := range parts {
		var p struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := decodeBlock(rp, &p); err != nil {
			return nil, err
		}
		switch p.Type {
		case "input_text", "output_text", "text":
			if p.Text != "" {
				text = append(text, p.Text)
			}
		default:
			b.opaque(p.Type)
		}
	}
	return text, nil
}
