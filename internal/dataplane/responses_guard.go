package dataplane

// What a /v1/responses request may reach at the provider. Tenants can share a
// provider credential, so anything that names state the provider holds and the
// gateway cannot tie to this key is refused. Hosted tools are granted through
// the key's extra_fields as "tool:<type>", as on /v1/messages.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/zapway/zapway/internal/policy"
)

// freeTools are the tools the client runs itself, plus tool search: none has a
// fee or provider state of its own.
var freeTools = []string{"function", "custom", "apply_patch", "local_shell", "computer", "computer_use",
	"computer_use_preview", "tool_search"}

// inlineItems are the input items that carry their own content, with the
// member that must be there. An item without it is a reference by id.
var inlineItems = map[string]string{
	"function_call":           "arguments",
	"function_call_output":    "output",
	"custom_tool_call":        "input",
	"custom_tool_call_output": "output",
	"reasoning":               "encrypted_content",
	"compaction":              "encrypted_content",
	"local_shell_call":        "action",
	"local_shell_call_output": "output",
	"shell_call":              "action",
	"shell_call_output":       "output",
	"apply_patch_call":        "operation",
	"apply_patch_call_output": "call_id",
	"computer_call":           "call_id",
	"computer_call_output":    "output",
	"tool_search_call":        "arguments",
	"tool_search_output":      "tools",
}

// hostedItems are the history items of hosted tools a client may replay when
// its key has one of the tools, again with the member that shows it is inline.
var hostedItems = map[string]struct {
	member string
	tools  []string
}{
	"web_search_call": {"action", []string{"web_search", "web_search_preview"}},
	"mcp_call":        {"arguments", []string{"mcp"}},
	"mcp_list_tools":  {"tools", []string{"mcp"}},
}

var errDuplicateKey = errors.New("duplicate object key")

// uniqueKeys refuses a body where one object names a key twice: the gateway and
// the provider could read different values.
func uniqueKeys(body []byte) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	type level struct {
		keys  map[string]bool // nil in an array
		value bool            // an object member's value comes next
	}
	var stack []level
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok && (d == '}' || d == ']') {
			stack = stack[:len(stack)-1]
			continue
		}
		if n := len(stack); n > 0 && stack[n-1].keys != nil {
			top := &stack[n-1]
			if !top.value {
				k, _ := tok.(string)
				if top.keys[k] {
					return errDuplicateKey
				}
				top.keys[k], top.value = true, true
				continue
			}
			top.value = false
		}
		switch tok {
		case json.Delim('{'):
			stack = append(stack, level{keys: map[string]bool{}})
		case json.Delim('['):
			stack = append(stack, level{})
		}
	}
}

func refuse(code, msg string) *apiError {
	return &apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: code, Message: msg}
}

var (
	errResponsesShape = refuse("invalid_request", "The request body has an unsupported shape.")
	errReference      = refuse("unsupported_reference",
		"The request refers to something stored at the provider by id. Send the content itself, or continue with previous_response_id.")
)

// checkResponses returns why a Responses body may not be sent, or nil.
func checkResponses(eff *policy.Effective, body []byte) *apiError {
	if err := uniqueKeys(body); err != nil {
		return refuse("invalid_request", "The request body repeats a key or is not valid JSON.")
	}
	var f map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&f); err != nil {
		return errResponsesShape
	}
	if present(f["conversation"]) {
		return refuse("unsupported_reference", "'conversation' is not supported. Use previous_response_id.")
	}
	if present(f["prompt"]) && !eff.AllowsField("prompt") {
		return refuse("unsupported_reference",
			"Stored prompt templates are not allowed for this API key. An administrator can permit them by adding \"prompt\" to the key's extra_fields.")
	}
	if e := checkTools(eff, f["tools"]); e != nil {
		return e
	}
	switch in := f["input"].(type) {
	case nil, string:
		return nil
	case []any:
		for _, it := range in {
			if e := checkItem(eff, it); e != nil {
				return e
			}
		}
		return nil
	}
	return errResponsesShape
}

func present(v any) bool { return v != nil && v != "" }

func checkTools(eff *policy.Effective, v any) *apiError {
	if v == nil {
		return nil
	}
	list, ok := v.([]any)
	if !ok {
		return errResponsesShape
	}
	for _, x := range list {
		tool, ok := x.(map[string]any)
		typ, isString := tool["type"].(string)
		if !ok || !isString {
			return errResponsesShape
		}
		if typ == "namespace" {
			if e := checkTools(eff, tool["tools"]); e != nil {
				return e
			}
			continue
		}
		env, _ := tool["environment"].(map[string]any)
		if slices.Contains(freeTools, undated(typ)) || typ == "shell" && env["type"] == "local" || eff.AllowsField("tool:"+undated(typ)) {
			continue
		}
		e := toolError(typ)
		return &e
	}
	return nil
}

func checkItem(eff *policy.Effective, v any) *apiError {
	item, ok := v.(map[string]any)
	if !ok {
		return errResponsesShape
	}
	typ, isString := item["type"].(string)
	if item["type"] != nil && !isString {
		return errResponsesShape
	}
	switch h, hosted := hostedItems[typ]; {
	case typ == "" || typ == "message":
		if role, _ := item["role"].(string); role == "" || item["content"] == nil {
			return errReference
		}
	case inlineItems[typ] != "":
		if item[inlineItems[typ]] == nil {
			return errReference
		}
		// Encrypted items are nothing without their payload.
		if inlineItems[typ] == "encrypted_content" && !present(item["encrypted_content"]) {
			return errReference
		}
		// A tool search result defines tools, which need the same grant.
		if typ == "tool_search_output" {
			if e := checkTools(eff, item["tools"]); e != nil {
				return e
			}
		}
	case hosted:
		if item[h.member] == nil || !slices.ContainsFunc(h.tools, func(t string) bool { return eff.AllowsField("tool:" + t) }) {
			return errReference
		}
	default:
		return errReference
	}
	if hasFileID(item) && !eff.AllowsField("file_id") {
		return refuse("unsupported_reference",
			"Files stored at the provider are not allowed for this API key. Send the content itself.")
	}
	return nil
}

// hasFileID reports whether v names an uploaded file. Tool arguments are
// strings, so they are not searched.
func hasFileID(v any) bool {
	switch t := v.(type) {
	case []any:
		return slices.ContainsFunc(t, hasFileID)
	case map[string]any:
		if t["file_id"] != nil {
			return true
		}
		for _, x := range t {
			if hasFileID(x) {
				return true
			}
		}
	}
	return false
}
