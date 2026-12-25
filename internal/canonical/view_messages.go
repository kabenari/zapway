package canonical

import "encoding/json"

// messagesBody is the slice of an Anthropic Messages request the view reads.
// Every other field is ignored.
type messagesBody struct {
	System   json.RawMessage `json:"system"`
	Messages []struct {
		Role    Role            `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

// messagesBlock is the slice of a Messages content block the view reads.
type messagesBlock struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Content json.RawMessage `json:"content"` // tool_result payload
}

func viewFromMessagesBody(body []byte) (ContentView, error) {
	var in messagesBody
	if err := decodeObject(body, &in); err != nil {
		return ContentView{}, err
	}
	var b viewBuilder
	if err := b.messagesContent(RoleSystem, in.System); err != nil {
		return ContentView{}, err
	}
	for _, m := range in.Messages {
		if err := b.messagesContent(m.Role, m.Content); err != nil {
			return ContentView{}, err
		}
	}
	return b.v, nil
}

func viewFromMessagesResponseBody(body []byte) (ContentView, error) {
	var in struct {
		Role    Role            `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := decodeObject(body, &in); err != nil {
		return ContentView{}, err
	}
	role := in.Role
	if role == "" {
		role = RoleAssistant
	}
	var b viewBuilder
	if err := b.messagesContent(role, in.Content); err != nil {
		return ContentView{}, err
	}
	return b.v, nil
}

// messagesContent handles a Messages "system" or message "content" value:
// null, a string, or an array of blocks. A tool_result block flushes the open
// message, becomes a tool message, and later blocks start a new message of the
// original role.
func (b *viewBuilder) messagesContent(role Role, raw json.RawMessage) error {
	switch rawKind(raw) {
	case 'n':
		return nil
	case 's':
		s, err := rawString(raw)
		if err != nil {
			return err
		}
		if s != "" {
			b.emit(role, []string{s})
		}
		return nil
	case 'a':
	default:
		return shapeErr(errNotStringOrArray)
	}
	blocks, err := rawArray(raw)
	if err != nil {
		return err
	}
	var parts []string
	for _, rb := range blocks {
		var blk messagesBlock
		if err := decodeBlock(rb, &blk); err != nil {
			return err
		}
		switch blk.Type {
		case "text":
			if blk.Text != "" {
				parts = append(parts, blk.Text)
			}
		case "tool_result":
			b.emit(role, parts)
			parts = nil
			text, err := b.messagesToolResult(blk.Content)
			if err != nil {
				return err
			}
			b.emit(RoleTool, text)
		default:
			b.opaque(blk.Type)
		}
	}
	b.emit(role, parts)
	return nil
}

// messagesToolResult returns the text of a tool_result's content (a string or
// an array of blocks); non-text blocks are recorded as opaque.
func (b *viewBuilder) messagesToolResult(raw json.RawMessage) ([]string, error) {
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
	blocks, err := rawArray(raw)
	if err != nil {
		return nil, err
	}
	var parts []string
	for _, rb := range blocks {
		var blk messagesBlock
		if err := decodeBlock(rb, &blk); err != nil {
			return nil, err
		}
		if blk.Type == "text" {
			if blk.Text != "" {
				parts = append(parts, blk.Text)
			}
			continue
		}
		b.opaque(blk.Type)
	}
	return parts, nil
}
