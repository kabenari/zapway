package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// effortBudgets maps a reasoning effort to a thinkingBudget in tokens. The
// figures are this adapter's choice; revisit them as models change.
var effortBudgets = map[string]int{"low": 1024, "medium": 8192, "high": 24576}

// imageMIME maps a file extension to the MIME type Gemini's fileData needs.
var imageMIME = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".webp": "image/webp", ".gif": "image/gif", ".heic": "image/heic", ".heif": "image/heif",
}

type wireRequest struct {
	Contents          []wireContent     `json:"contents"`
	SystemInstruction *wireContent      `json:"systemInstruction,omitempty"`
	Tools             []wireToolSet     `json:"tools,omitempty"`
	ToolConfig        *wireToolConfig   `json:"toolConfig,omitempty"`
	GenerationConfig  *wireGenerateConf `json:"generationConfig,omitempty"`
}

type wireContent struct {
	Role  string     `json:"role,omitempty"`
	Parts []wirePart `json:"parts"`
}

// wirePart is a content part on the request and on the response; the fields
// in use depend on the kind of part.
type wirePart struct {
	Text             *string       `json:"text,omitempty"`
	Thought          bool          `json:"thought,omitempty"`
	ThoughtSignature string        `json:"thoughtSignature,omitempty"`
	InlineData       *wireBlob     `json:"inlineData,omitempty"`
	FileData         *wireFileData `json:"fileData,omitempty"`
	FunctionCall     *wireCall     `json:"functionCall,omitempty"`
	FunctionResponse *wireCallResp `json:"functionResponse,omitempty"`
}

type wireBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type wireFileData struct {
	MimeType string `json:"mimeType"`
	FileURI  string `json:"fileUri"`
}

type wireCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type wireCallResp struct {
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}

type wireToolSet struct {
	FunctionDeclarations []wireFuncDecl `json:"functionDeclarations"`
}

type wireFuncDecl struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description,omitempty"`
	ParametersJSONSchema json.RawMessage `json:"parametersJsonSchema,omitempty"`
}

type wireToolConfig struct {
	FunctionCallingConfig wireCallingConfig `json:"functionCallingConfig"`
}

type wireCallingConfig struct {
	Mode                 string   `json:"mode"`
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

type wireGenerateConf struct {
	MaxOutputTokens    *int            `json:"maxOutputTokens,omitempty"`
	Temperature        *float64        `json:"temperature,omitempty"`
	TopP               *float64        `json:"topP,omitempty"`
	TopK               *int            `json:"topK,omitempty"`
	StopSequences      []string        `json:"stopSequences,omitempty"`
	CandidateCount     *int            `json:"candidateCount,omitempty"`
	Seed               *int64          `json:"seed,omitempty"`
	PresencePenalty    *float64        `json:"presencePenalty,omitempty"`
	FrequencyPenalty   *float64        `json:"frequencyPenalty,omitempty"`
	ResponseMimeType   string          `json:"responseMimeType,omitempty"`
	ResponseJSONSchema json.RawMessage `json:"responseJsonSchema,omitempty"`
	ThinkingConfig     *wireThinking   `json:"thinkingConfig,omitempty"`
}

type wireThinking struct {
	ThinkingBudget  int  `json:"thinkingBudget"`
	IncludeThoughts bool `json:"includeThoughts"`
}

func badRequest(format string, args ...any) error {
	return gwerr.New(gwerr.KindBadRequest, 0, "", fmt.Sprintf(format, args...))
}

func strp(s string) *string { return &s }

// buildPath returns the request path (and query) for model. The model is the
// upstream id: a bare name such as gemini-2.5-flash, optionally with a leading
// "models/". Anything that could change the path or the method is rejected.
func buildPath(model string, stream bool, s settings) (string, error) {
	model = strings.TrimPrefix(model, "models/")
	if model == "" || strings.ContainsAny(model, "/:?#") {
		return "", badRequest("model must be a bare gemini model id")
	}
	p := "/" + s.APIVersion + "/models/" + url.PathEscape(model)
	if stream {
		return p + ":streamGenerateContent?alt=sse", nil
	}
	return p + ":generateContent", nil
}

// buildRequest returns the JSON body for one generateContent call. It reads
// req and allocates new structures; it never mutates req.
func buildRequest(req *canonical.ChatRequest) ([]byte, error) {
	w := wireRequest{}
	var err error
	if w.SystemInstruction, w.Contents, err = buildContents(req.Messages); err != nil {
		return nil, err
	}
	if w.Tools, err = buildTools(req.Tools); err != nil {
		return nil, err
	}
	if w.ToolConfig, err = buildToolConfig(req.ToolChoice); err != nil {
		return nil, err
	}
	if w.GenerationConfig, err = buildGenerationConfig(req); err != nil {
		return nil, err
	}
	b, err := json.Marshal(w)
	if err != nil {
		return nil, gwerr.Wrap(gwerr.KindBadRequest, fmt.Errorf("encode request: %w", err))
	}
	return b, nil
}

func buildContents(msgs []canonical.Message) (system *wireContent, out []wireContent, err error) {
	callNames := map[string]string{} // tool_call_id -> function name, from assistant turns so far
	var sysParts []wirePart
	for i, m := range msgs {
		switch m.Role {
		case canonical.RoleSystem, canonical.RoleDeveloper:
			parts, perr := textParts(m.Content.Parts)
			if perr != nil {
				return nil, nil, perr
			}
			sysParts = append(sysParts, parts...)
		case canonical.RoleUser:
			parts, perr := userParts(m.Content.Parts)
			if perr != nil {
				return nil, nil, perr
			}
			out = appendTurn(out, "user", parts)
		case canonical.RoleTool:
			name, ok := callNames[m.ToolCallID]
			if !ok {
				return nil, nil, badRequest("messages[%d]: tool_call_id matches no earlier assistant tool call", i)
			}
			out = appendTurn(out, "user", []wirePart{{FunctionResponse: &wireCallResp{Name: name, Response: toolResponse(m.Content.Text())}}})
		case canonical.RoleAssistant:
			parts, perr := assistantParts(m)
			if perr != nil {
				return nil, nil, perr
			}
			for _, tc := range m.ToolCalls {
				callNames[tc.ID] = tc.Function.Name
			}
			out = appendTurn(out, "model", parts)
		default:
			return nil, nil, badRequest("messages[%d]: unsupported role %q", i, m.Role)
		}
	}
	if len(sysParts) > 0 {
		system = &wireContent{Parts: sysParts}
	}
	return system, out, nil
}

// appendTurn adds parts to the last turn when it has the same role, and opens
// a new turn otherwise.
func appendTurn(turns []wireContent, role string, parts []wirePart) []wireContent {
	if len(parts) == 0 {
		return turns
	}
	if n := len(turns); n > 0 && turns[n-1].Role == role {
		turns[n-1].Parts = append(turns[n-1].Parts, parts...)
		return turns
	}
	return append(turns, wireContent{Role: role, Parts: parts})
}

// toolResponse wraps a tool result for functionResponse.response, which must be
// a JSON object. A result that already is one is sent as is.
func toolResponse(text string) json.RawMessage {
	var buf bytes.Buffer
	if t := strings.TrimSpace(text); strings.HasPrefix(t, "{") && json.Compact(&buf, []byte(t)) == nil {
		return buf.Bytes()
	}
	b, _ := json.Marshal(map[string]string{"result": text})
	return b
}

func textParts(parts []canonical.ContentPart) ([]wirePart, error) {
	var out []wirePart
	for _, p := range parts {
		if p.Type != "text" {
			return nil, badRequest("unsupported content part type %q here", p.Type)
		}
		if p.Text != "" {
			out = append(out, wirePart{Text: strp(p.Text)})
		}
	}
	return out, nil
}

// userParts maps user content. cache_control and citations are dropped: Gemini
// context caching is a separate resource API.
func userParts(parts []canonical.ContentPart) ([]wirePart, error) {
	var out []wirePart
	for _, p := range parts {
		switch p.Type {
		case "text":
			if p.Text != "" {
				out = append(out, wirePart{Text: strp(p.Text)})
			}
		case "image_url":
			if p.ImageURL == nil {
				return nil, badRequest("image_url part has no image_url")
			}
			part, err := imagePart(p.ImageURL.URL)
			if err != nil {
				return nil, err
			}
			out = append(out, part)
		default:
			return nil, badRequest("unsupported content part type %q", p.Type)
		}
	}
	return out, nil
}

func imagePart(u string) (wirePart, error) {
	if rest, ok := strings.CutPrefix(u, "data:"); ok {
		meta, data, ok := strings.Cut(rest, ",")
		mime, enc, _ := strings.Cut(meta, ";")
		if !ok || enc != "base64" || mime == "" || data == "" {
			return wirePart{}, badRequest("image data URL must be data:<mime>;base64,<payload>")
		}
		return wirePart{InlineData: &wireBlob{MimeType: mime, Data: data}}, nil
	}
	if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
		parsed, err := url.Parse(u)
		if err != nil {
			return wirePart{}, badRequest("image URL is not valid")
		}
		mime, ok := imageMIME[strings.ToLower(path.Ext(parsed.Path))]
		if !ok {
			return wirePart{}, badRequest("image URL has an unknown file extension; use a data URL")
		}
		return wirePart{FileData: &wireFileData{MimeType: mime, FileURI: u}}, nil
	}
	return wirePart{}, badRequest("image URL must be a data URL or an http(s) URL")
}

// assistantParts maps an assistant turn: thought parts first, then text, then
// one functionCall per tool call. A signature that Gemini returned on a
// non-thought part is sent back on the first functionCall, else on the first
// text part, else on a part of its own, which is how Gemini continues a
// thinking turn.
func assistantParts(m canonical.Message) ([]wirePart, error) {
	var thought, rest []wirePart
	sig := ""
	for _, r := range m.Reasoning {
		switch {
		case r.Type == "thinking" && r.Text != "":
			thought = append(thought, wirePart{Text: strp(r.Text), Thought: true, ThoughtSignature: r.Signature})
		case r.Data != "":
			sig = r.Data
		case r.Signature != "":
			sig = r.Signature
		}
	}
	text, err := textParts(m.Content.Parts)
	if err != nil {
		return nil, err
	}
	rest = append(rest, text...)
	for _, tc := range m.ToolCalls {
		args, err := toolArgs(tc.Function.Arguments)
		if err != nil {
			return nil, err
		}
		rest = append(rest, wirePart{FunctionCall: &wireCall{Name: tc.Function.Name, Args: args}})
	}
	if sig != "" {
		attached := false
		for i := range rest {
			if rest[i].FunctionCall != nil {
				rest[i].ThoughtSignature = sig
				attached = true
				break
			}
		}
		if !attached && len(text) > 0 {
			rest[0].ThoughtSignature = sig
			attached = true
		}
		if !attached {
			rest = append(rest, wirePart{Text: strp(""), ThoughtSignature: sig})
		}
	}
	return append(thought, rest...), nil
}

func toolArgs(args string) (json.RawMessage, error) {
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

func buildTools(tools []canonical.Tool) ([]wireToolSet, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	decls := make([]wireFuncDecl, 0, len(tools))
	for i, t := range tools {
		if t.Type != "function" {
			return nil, badRequest("tools[%d]: unsupported tool type %q", i, t.Type)
		}
		d := wireFuncDecl{Name: t.Function.Name, Description: t.Function.Description}
		if s := bytes.TrimSpace(t.Function.Parameters); len(s) > 0 && !bytes.Equal(s, []byte("null")) {
			d.ParametersJSONSchema = t.Function.Parameters
		}
		decls = append(decls, d)
	}
	return []wireToolSet{{FunctionDeclarations: decls}}, nil
}

func buildToolConfig(raw json.RawMessage) (*wireToolConfig, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		mode := map[string]string{"auto": "AUTO", "none": "NONE", "required": "ANY"}[s]
		if mode == "" {
			return nil, badRequest("unsupported tool_choice %q", s)
		}
		return &wireToolConfig{FunctionCallingConfig: wireCallingConfig{Mode: mode}}, nil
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
	return &wireToolConfig{FunctionCallingConfig: wireCallingConfig{Mode: "ANY", AllowedFunctionNames: []string{o.Function.Name}}}, nil
}

func buildGenerationConfig(req *canonical.ChatRequest) (*wireGenerateConf, error) {
	g := wireGenerateConf{
		MaxOutputTokens:  req.OutputLimit(),
		Temperature:      req.Temperature,
		TopP:             req.TopP,
		CandidateCount:   req.N,
		Seed:             req.Seed,
		PresencePenalty:  req.PresencePenalty,
		FrequencyPenalty: req.FrequencyPenalty,
	}
	if len(req.Stop) > 0 {
		g.StopSequences = append([]string(nil), req.Stop...)
	}
	if raw, ok := req.Extra["top_k"]; ok {
		var k int
		if err := json.Unmarshal(raw, &k); err != nil {
			return nil, badRequest("top_k must be an integer")
		}
		g.TopK = &k
	}
	if err := applyResponseFormat(&g, req.ResponseFormat); err != nil {
		return nil, err
	}
	th, err := buildThinking(req.Reasoning)
	if err != nil {
		return nil, err
	}
	g.ThinkingConfig = th
	if g.isZero() {
		return nil, nil
	}
	return &g, nil
}

func (g wireGenerateConf) isZero() bool {
	return g.MaxOutputTokens == nil && g.Temperature == nil && g.TopP == nil && g.TopK == nil &&
		len(g.StopSequences) == 0 && g.CandidateCount == nil && g.Seed == nil &&
		g.PresencePenalty == nil && g.FrequencyPenalty == nil && g.ResponseMimeType == "" &&
		len(g.ResponseJSONSchema) == 0 && g.ThinkingConfig == nil
}

func applyResponseFormat(g *wireGenerateConf, raw json.RawMessage) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var rf struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Schema json.RawMessage `json:"schema"`
		} `json:"json_schema"`
	}
	if err := json.Unmarshal(raw, &rf); err != nil {
		return badRequest("response_format must be an object")
	}
	switch rf.Type {
	case "text", "":
	case "json_object":
		g.ResponseMimeType = "application/json"
	case "json_schema":
		g.ResponseMimeType = "application/json"
		if s := bytes.TrimSpace(rf.JSONSchema.Schema); len(s) > 0 && !bytes.Equal(s, []byte("null")) {
			g.ResponseJSONSchema = rf.JSONSchema.Schema
		}
	default:
		return badRequest("unsupported response_format type %q", rf.Type)
	}
	return nil
}

func buildThinking(r *canonical.ReasoningConfig) (*wireThinking, error) {
	if r == nil {
		return nil, nil
	}
	switch {
	case r.BudgetTokens != nil:
		if *r.BudgetTokens < -1 {
			return nil, badRequest("thinking budget must be -1 (dynamic) or at least 0")
		}
		return &wireThinking{ThinkingBudget: *r.BudgetTokens, IncludeThoughts: true}, nil
	case r.Effort == "":
		return nil, nil
	}
	b, ok := effortBudgets[r.Effort]
	if !ok {
		return nil, badRequest("unsupported reasoning effort %q", r.Effort)
	}
	return &wireThinking{ThinkingBudget: b, IncludeThoughts: true}, nil
}
