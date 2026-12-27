package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/telemetry"
)

// ChatRequest asks a model for its next turn with one server's tools offered,
// for the admin playground. Messages are chat-completions messages.
type ChatRequest struct {
	KeyID, ServerID, Model string
	Messages               []json.RawMessage
	Metadata, TraceID      string
}

// ChatReply is the model's turn. When Status is not 200, Error is the data
// plane's error body and Message is nil.
type ChatReply struct {
	Status  int
	Error   []byte
	Message json.RawMessage
	Event   telemetry.Event
}

type buffered struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *buffered) Header() http.Header         { return b.header }
func (b *buffered) WriteHeader(code int)        { b.status = code }
func (b *buffered) Write(p []byte) (int, error) { return b.body.Write(p) }

var notFunctionName = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// functionNames gives each tool a name every model accepts, and the way back.
func functionNames(tools []Tool) (names []string, back map[string]string) {
	back = map[string]string{}
	for i, t := range tools {
		n := notFunctionName.ReplaceAllString(t.Name, "_")
		n = n[:min(len(n), 60)]
		if _, taken := back[n]; taken {
			n += "_" + strconv.Itoa(i)
		}
		back[n], names = t.Name, append(names, n)
	}
	return names, back
}

// Chat runs one non-streaming chat request as the key, offering the server's
// tools. A tool the model asks for is named as the server names it; nothing is
// called here, so a person can approve each call first.
func (g *Gateway) Chat(ctx context.Context, r ChatRequest) (ChatReply, error) {
	tools, err := g.ServerTools(ctx, r.KeyID, r.ServerID)
	if err != nil {
		return ChatReply{}, err
	}
	names, back := functionNames(tools)
	offered := map[string]string{}
	defs := make([]any, len(tools))
	for i, t := range tools {
		offered[t.Name] = names[i]
		defs[i] = map[string]any{"type": "function", "function": map[string]any{
			"name": names[i], "description": t.Description, "parameters": t.InputSchema,
		}}
	}
	messages := make([]any, len(r.Messages))
	for i, m := range r.Messages {
		messages[i] = renameCalls(m, offered)
	}
	doc := map[string]any{"model": r.Model, "messages": messages}
	if len(defs) > 0 {
		doc["tools"] = defs
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return ChatReply{}, err
	}
	header := http.Header{"Content-Type": {"application/json"}}
	if r.Metadata != "" {
		header.Set("x-gw-metadata", r.Metadata)
	}
	out := &buffered{header: http.Header{}, status: http.StatusOK}
	ev, err := g.dp.RunAsKey(ctx, out, dataplane.JobRequest{Endpoint: "/v1/chat/completions", KeyID: r.KeyID,
		TraceID: r.TraceID, Header: header, Body: body, Timeout: callTimeout})
	if err != nil {
		return ChatReply{}, err
	}
	reply := ChatReply{Status: out.status, Event: ev}
	var res struct {
		Choices []struct {
			Message json.RawMessage `json:"message"`
		} `json:"choices"`
	}
	if out.status != http.StatusOK || json.Unmarshal(out.body.Bytes(), &res) != nil || len(res.Choices) == 0 {
		if reply.Status == http.StatusOK {
			reply.Status = http.StatusBadGateway
		}
		reply.Error = out.body.Bytes()
		return reply, nil
	}
	reply.Message, err = json.Marshal(renameCalls(res.Choices[0].Message, back))
	return reply, err
}

// renameCalls maps the tool names of a message's tool_calls through names.
func renameCalls(raw json.RawMessage, names map[string]string) any {
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&m) != nil {
		return raw
	}
	calls, _ := m["tool_calls"].([]any)
	for _, c := range calls {
		call, _ := c.(map[string]any)
		fn, _ := call["function"].(map[string]any)
		if name, ok := fn["name"].(string); ok && names[name] != "" {
			fn["name"] = names[name]
		}
	}
	return m
}
