package dataplane

// /v1/responses (WI-33): which target holds a stored reply (D2), and the
// translator for targets that do not take a Responses body. A translated reply
// is never stored, so it cannot be continued.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/affinity"
	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/pkg/gwerr"
)

// warnStoreIgnored says a translated target did not store the response (D2).
const warnStoreIgnored = "store_ignored"

// maxResponseID bounds an id held in the affinity table.
const maxResponseID = 256

var (
	errPreviousNotFound = apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "previous_response_not_found",
		Message: "The response named by previous_response_id was not found. It may have expired, not been stored, or belong to another API key."}
	errAffinityUnavailable = apiError{Status: http.StatusServiceUnavailable, Type: typeAPI, Code: "affinity_target_unavailable",
		Message: "The target that holds previous_response_id is not available for this request."}
)

// previous returns where the response key wants to continue lives. It answers
// the same for another key's response as for one that never existed.
func (c *call) previous(key *snapshot.Key, id string) (*affinity.Entry, bool) {
	a, ok := c.h.affinity.Get(affinity.Ref{KeyID: key.ID, ResponseID: id})
	if !ok || a.OrgID != key.OrgID {
		return nil, false
	}
	return &a, true
}

// pinPlan narrows plan to the target and checks that its credential is still
// there.
func pinPlan(plan *router.Plan, a *affinity.Entry) (*router.Plan, bool) {
	plan, ok := plan.Pin(a.Slug, a.ProviderID)
	if !ok {
		return nil, false
	}
	if a.CredentialID == "" {
		return plan, true
	}
	for _, cred := range plan.Leaves()[0].Provider.Credentials {
		if cred.ID == a.CredentialID {
			return plan, true
		}
	}
	return nil, false
}

// pinnedError replaces the routing errors that mean the pinned target is gone.
// The client's own faults (denied, incompatible, unknown model) stay.
func pinnedError(e apiError) apiError {
	switch e.Code {
	case "no_available_target", "provider_misconfigured", "unsupported_capability":
		return errAffinityUnavailable
	}
	return e
}

// targetDown reports whether an attempt failed because the target is down.
func targetDown(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || gwerr.KindOf(err) == gwerr.KindRetryable
}

// remember records that the response id can be continued on this request's
// target. It does nothing when the response is not stored.
func (c *call) remember(id string, tokens int) {
	if c.stored == nil || id == "" || len(id) > maxResponseID {
		return
	}
	a := *c.stored
	a.ResponseID, a.Tokens = id, int64(tokens)
	c.h.affinity.Put(a)
}

// forget drops a response whose reply a guardrail stopped.
func (c *call) forget(id string) {
	if c.stored != nil && id != "" {
		c.h.affinity.Delete(affinity.Ref{KeyID: c.stored.KeyID, ResponseID: id})
	}
}

func responseID(body []byte) string {
	var r struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(body, &r) != nil {
		return ""
	}
	return r.ID
}

type responsesTranslator struct{}

var _ surfaceTranslator = responsesTranslator{}

type respPart struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ImageURL string `json:"image_url"`
	Detail   string `json:"detail"`
}

// parts reads a content or output value: a string or input parts.
func parts(raw json.RawMessage) ([]canonical.ContentPart, error) {
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, errUntranslatable
		}
		return canonical.TextContent(s).Parts, nil
	}
	var in []respPart
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, errUntranslatable
	}
	out := make([]canonical.ContentPart, 0, len(in))
	for _, p := range in {
		switch {
		case p.Type == "input_text" || p.Type == "output_text" || p.Type == "text":
			out = append(out, canonical.ContentPart{Type: "text", Text: p.Text})
		case p.Type == "input_image" && p.ImageURL != "":
			out = append(out, canonical.ContentPart{Type: "image_url", ImageURL: &canonical.ImageURL{URL: p.ImageURL, Detail: p.Detail}})
		default:
			return nil, errUntranslatable
		}
	}
	return out, nil
}

// Request implements surfaceTranslator. Reasoning settings and cache hints
// have no portable canonical form and are dropped.
func (responsesTranslator) Request(body []byte) (*canonical.ChatRequest, error) {
	var in struct {
		Model           string          `json:"model"`
		Instructions    string          `json:"instructions"`
		Input           json.RawMessage `json:"input"`
		MaxOutputTokens *int            `json:"max_output_tokens"`
		Temperature     *float64        `json:"temperature"`
		TopP            *float64        `json:"top_p"`
		TopLogprobs     *int            `json:"top_logprobs"`
		Prompt          json.RawMessage `json:"prompt"`
		User            string          `json:"user"`
		Parallel        *bool           `json:"parallel_tool_calls"`
		ToolChoice      json.RawMessage `json:"tool_choice"`
		Tools           []struct {
			Type        string          `json:"type"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
			Strict      *bool           `json:"strict"`
		} `json:"tools"`
		Text struct {
			Format *struct {
				Type        string          `json:"type"`
				Name        string          `json:"name"`
				Description string          `json:"description,omitempty"`
				Schema      json.RawMessage `json:"schema"`
				Strict      *bool           `json:"strict,omitempty"`
			} `json:"format"`
		} `json:"text"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.Prompt != nil && string(in.Prompt) != "null" ||
		in.TopLogprobs != nil && *in.TopLogprobs > 0 {
		return nil, errUntranslatable
	}
	out := &canonical.ChatRequest{Model: in.Model, MaxTokens: in.MaxOutputTokens, Temperature: in.Temperature, TopP: in.TopP, User: in.User}
	if in.Instructions != "" {
		out.Messages = append(out.Messages, canonical.Message{Role: canonical.RoleSystem, Content: canonical.TextContent(in.Instructions)})
	}
	if err := translateInput(out, in.Input); err != nil {
		return nil, err
	}
	for _, t := range in.Tools {
		if t.Type != "function" {
			return nil, errUntranslatable
		}
		out.Tools = append(out.Tools, canonical.Tool{Type: "function",
			Function: canonical.ToolFunction{Name: t.Name, Description: t.Description, Parameters: t.Parameters, Strict: t.Strict}})
	}
	if raw := in.ToolChoice; len(raw) > 0 && string(raw) != "null" {
		if raw[0] == '"' {
			out.ToolChoice = raw
		} else {
			var tc struct{ Type, Name string }
			if err := json.Unmarshal(raw, &tc); err != nil || tc.Type != "function" {
				return nil, errUntranslatable
			}
			b, err := json.Marshal(map[string]any{"type": "function", "function": map[string]string{"name": tc.Name}})
			if err != nil {
				return nil, errUntranslatable
			}
			out.ToolChoice = b
		}
	}
	if in.Parallel != nil {
		b, err := json.Marshal(*in.Parallel)
		if err != nil {
			return nil, errUntranslatable
		}
		out.Extra = canonical.Extra{"parallel_tool_calls": b}
	}
	if f := in.Text.Format; f != nil {
		var format any
		switch f.Type {
		case "text":
		case "json_object":
			format = map[string]string{"type": f.Type}
		case "json_schema":
			format = map[string]any{"type": f.Type, "json_schema": map[string]any{
				"name": f.Name, "description": f.Description, "schema": f.Schema, "strict": f.Strict != nil && *f.Strict}}
		default:
			return nil, errUntranslatable
		}
		if format != nil {
			b, err := json.Marshal(format)
			if err != nil {
				return nil, errUntranslatable
			}
			out.ResponseFormat = b
		}
	}
	return out, nil
}

func translateInput(out *canonical.ChatRequest, raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return errUntranslatable
	}
	if raw[0] == '"' {
		p, err := parts(raw)
		out.Messages = append(out.Messages, canonical.Message{Role: canonical.RoleUser, Content: canonical.Content{Parts: p}})
		return err
	}
	var items []struct {
		Type      string          `json:"type"`
		Role      canonical.Role  `json:"role"`
		Content   json.RawMessage `json:"content"`
		CallID    string          `json:"call_id"`
		Name      string          `json:"name"`
		Arguments string          `json:"arguments"`
		Output    json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return errUntranslatable
	}
	for _, it := range items {
		switch it.Type {
		case "", "message":
			role := it.Role
			switch role {
			case canonical.RoleDeveloper:
				role = canonical.RoleSystem
			case canonical.RoleUser, canonical.RoleAssistant, canonical.RoleSystem:
			default:
				return errUntranslatable
			}
			p, err := parts(it.Content)
			if err != nil {
				return err
			}
			out.Messages = append(out.Messages, canonical.Message{Role: role, Content: canonical.Content{Parts: p}})
		case "function_call":
			tc := canonical.ToolCall{ID: it.CallID, Type: "function", Function: canonical.ToolCallFunction{Name: it.Name, Arguments: it.Arguments}}
			// Calls of one turn belong to one assistant message.
			if n := len(out.Messages); n > 0 && out.Messages[n-1].Role == canonical.RoleAssistant {
				out.Messages[n-1].ToolCalls = append(out.Messages[n-1].ToolCalls, tc)
				continue
			}
			out.Messages = append(out.Messages, canonical.Message{Role: canonical.RoleAssistant, ToolCalls: []canonical.ToolCall{tc}})
		case "function_call_output":
			p, err := parts(it.Output)
			if err != nil {
				return err
			}
			var text []string
			for _, part := range p {
				if part.Type != "text" {
					return errUntranslatable
				}
				text = append(text, part.Text)
			}
			out.Messages = append(out.Messages, canonical.Message{Role: canonical.RoleTool, ToolCallID: it.CallID,
				Content: canonical.TextContent(strings.Join(text, "\n"))})
		default:
			return errUntranslatable
		}
	}
	return nil
}

func responsesUsageBody(u canonical.Usage) map[string]any {
	return map[string]any{
		"input_tokens": u.PromptTokens, "input_tokens_details": map[string]int{"cached_tokens": u.CachedTokens},
		"output_tokens": u.CompletionTokens, "output_tokens_details": map[string]int{"reasoning_tokens": u.ReasoningTokens},
		"total_tokens": u.PromptTokens + u.CompletionTokens,
	}
}

// responseObject is the reply envelope of a translated response.
func responseObject(model, id string, created int64, status string, output []any) map[string]any {
	return map[string]any{"id": id, "object": "response", "created_at": created, "model": model,
		"status": status, "output": output, "store": false, "error": nil, "incomplete_details": nil}
}

// ending sets the final status of r from why the model stopped.
func ending(r map[string]any, finish canonical.FinishReason) string {
	switch finish {
	case canonical.FinishLength:
		r["status"], r["incomplete_details"] = "incomplete", map[string]string{"reason": "max_output_tokens"}
		return "response.incomplete"
	case canonical.FinishContentFilter:
		r["status"], r["incomplete_details"] = "incomplete", map[string]string{"reason": "content_filter"}
		return "response.incomplete"
	}
	return "response.completed"
}

func textPart(text string) map[string]any {
	return map[string]any{"type": "output_text", "text": text, "annotations": []any{}}
}

func messageItem(id, status string, content []any) map[string]any {
	return map[string]any{"type": "message", "id": id, "role": "assistant", "status": status, "content": content}
}

func callItem(id, callID, name, args, status string) map[string]any {
	return map[string]any{"type": "function_call", "id": id, "call_id": callID, "name": name, "arguments": args, "status": status}
}

// Response implements surfaceTranslator.
func (responsesTranslator) Response(model, id string, resp *canonical.ChatResponse, usage canonical.Usage) ([]byte, error) {
	if len(resp.Choices) == 0 {
		return nil, errors.New("reply has no choices")
	}
	ch := resp.Choices[0]
	output := []any{}
	if text := ch.Message.Content.Text(); text != "" {
		output = append(output, messageItem("msg_"+id, "completed", []any{textPart(text)}))
	}
	for _, tc := range ch.Message.ToolCalls {
		output = append(output, callItem("fc_"+tc.ID, tc.ID, tc.Function.Name, tc.Function.Arguments, "completed"))
	}
	r := responseObject(model, id, time.Now().Unix(), "completed", output)
	ending(r, ch.FinishReason)
	r["usage"] = responsesUsageBody(usage)
	return json.Marshal(r)
}

// responsesStream writes the Responses event sequence. One output item is open
// at a time.
type responsesStream struct {
	model, id string
	created   int64
	out       []byte
	seq       int
	started   bool
	output    []any // finished items

	open         string // "message", "function_call" or ""
	itemID       string
	callID, name string
	tool         int // canonical index of the open tool call
	text         strings.Builder
	finish       canonical.FinishReason
}

// Stream implements surfaceTranslator.
func (responsesTranslator) Stream(model, id string) surfaceStream {
	return &responsesStream{model: model, id: id, created: time.Now().Unix(), output: []any{}}
}

func (s *responsesStream) emit(typ string, data map[string]any) error {
	data["type"], data["sequence_number"] = typ, s.seq
	s.seq++
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	s.out = append(append(append(append(s.out, "event: "+typ+"\ndata: "...), b...), '\n'), '\n')
	return nil
}

// at is data placed on the open output item.
func (s *responsesStream) at(data map[string]any) map[string]any {
	data["output_index"], data["item_id"] = len(s.output), s.itemID
	if s.open == "message" {
		data["content_index"] = 0
	}
	return data
}

func (s *responsesStream) start() error {
	if s.started {
		return nil
	}
	s.started = true
	r := responseObject(s.model, s.id, s.created, "in_progress", []any{})
	return errors.Join(s.emit("response.created", map[string]any{"response": r}),
		s.emit("response.in_progress", map[string]any{"response": r}))
}

func (s *responsesStream) closeItem() error {
	var item map[string]any
	var err error
	switch s.open {
	case "":
		return nil
	case "message":
		part := textPart(s.text.String())
		item = messageItem(s.itemID, "completed", []any{part})
		err = errors.Join(s.emit("response.output_text.done", s.at(map[string]any{"text": s.text.String()})),
			s.emit("response.content_part.done", s.at(map[string]any{"part": part})))
	default:
		item = callItem(s.itemID, s.callID, s.name, s.text.String(), "completed")
		err = s.emit("response.function_call_arguments.done", s.at(map[string]any{"arguments": s.text.String(), "name": s.name}))
	}
	err = errors.Join(err, s.emit("response.output_item.done", map[string]any{"output_index": len(s.output), "item": item}))
	s.output, s.open = append(s.output, item), ""
	s.text.Reset()
	return err
}

func (s *responsesStream) openText() error {
	if s.open == "message" {
		return nil
	}
	if err := s.closeItem(); err != nil {
		return err
	}
	s.open, s.itemID = "message", "msg_"+s.id
	return errors.Join(
		s.emit("response.output_item.added", map[string]any{"output_index": len(s.output), "item": messageItem(s.itemID, "in_progress", []any{})}),
		s.emit("response.content_part.added", s.at(map[string]any{"part": textPart("")})))
}

func (s *responsesStream) openCall(tc *canonical.ToolCallDelta) error {
	if s.open == "function_call" && tc.Index == s.tool {
		return nil
	}
	// A later fragment of a closed call has no item to go to.
	if tc.Name == "" {
		return errors.New("interleaved tool call fragments")
	}
	if err := s.closeItem(); err != nil {
		return err
	}
	s.open, s.tool, s.callID, s.name, s.itemID = "function_call", tc.Index, tc.ID, tc.Name, "fc_"+tc.ID
	return s.emit("response.output_item.added", map[string]any{"output_index": len(s.output),
		"item": callItem(s.itemID, s.callID, s.name, "", "in_progress")})
}

// Event implements surfaceStream.
func (s *responsesStream) Event(ev canonical.Event) ([]byte, error) {
	s.out = s.out[:0]
	if ev.Choice != 0 {
		return nil, nil
	}
	switch ev.Type {
	case canonical.EventStart:
		return s.out, s.start()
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
			if err := s.openText(); err != nil {
				return nil, err
			}
			s.text.WriteString(d.Text)
			if err := s.emit("response.output_text.delta", s.at(map[string]any{"delta": d.Text})); err != nil {
				return nil, err
			}
		}
		if tc := d.ToolCall; tc != nil {
			if err := s.openCall(tc); err != nil {
				return nil, err
			}
			if tc.Arguments != "" {
				s.text.WriteString(tc.Arguments)
				return s.out, s.emit("response.function_call_arguments.delta", s.at(map[string]any{"delta": tc.Arguments}))
			}
		}
		return s.out, nil
	}
	return nil, nil
}

// End implements surfaceStream.
func (s *responsesStream) End(usage canonical.Usage) ([]byte, error) {
	s.out = s.out[:0]
	if err := errors.Join(s.start(), s.closeItem()); err != nil {
		return nil, err
	}
	r := responseObject(s.model, s.id, s.created, "completed", s.output)
	typ := ending(r, s.finish)
	r["usage"] = responsesUsageBody(usage)
	return s.out, s.emit(typ, map[string]any{"response": r})
}
