package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
)

// Path is the one address clients use.
const Path = "/mcp"

// nameSep joins a server's slug and a tool's name; a slug holds no underscore,
// so the first one splits them.
const nameSep = "__"

const (
	maxRequest  = 1 << 20
	listTimeout = 20 * time.Second
	callTimeout = 2 * time.Minute
)

var toolName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// ErrUnknownTool means the key was given no server with such a tool.
var ErrUnknownTool = errors.New("mcp: unknown tool")

// Gateway serves the MCP endpoint over the data plane.
type Gateway struct {
	dp     *dataplane.Gateway
	client *client
	log    *slog.Logger
}

// New builds the gateway and adds its route to the data plane. guard decides
// which server addresses may be dialled; nil allows no private one. A nil
// logger discards.
func New(dp *dataplane.Gateway, guard *netguard.Guard, log *slog.Logger) *Gateway {
	if guard == nil {
		guard = &netguard.Guard{}
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	g := &Gateway{dp: dp, client: newClient(guard), log: log}
	dp.HandleRoot(Path, g.serve)
	return g
}

func targetOf(s *snapshot.MCPServer) target {
	return target{url: s.URL, header: s.AuthHeader, secret: s.Secret.Reveal()}
}

// serverTools lists one server's tools, scrubbed and with unusable ones left
// out. x-mcp-header marks are removed: the gateway adds those headers itself.
func (g *Gateway) serverTools(ctx context.Context, s *snapshot.MCPServer) ([]Tool, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	t := targetOf(s)
	tools, err := g.client.tools(ctx, t)
	if err != nil {
		err = scrubError(err, t.secret)
		g.log.WarnContext(ctx, "mcp tools/list failed", "server", s.Slug, "server_id", s.ID, "error", err.Error())
		return nil, err
	}
	forms := secretForms(t.secret)
	out := tools[:0]
	for _, tl := range tools {
		tl.Name = scrubString(tl.Name, forms)
		if !toolName.MatchString(tl.Name) {
			continue
		}
		tl.Title, tl.Description = scrubString(tl.Title, forms), scrubString(tl.Description, forms)
		tl.InputSchema = stripHeaderMarks(scrubJSON(tl.InputSchema, t.secret))
		tl.OutputSchema = scrubJSON(tl.OutputSchema, t.secret)
		tl.Annotations = scrubJSON(tl.Annotations, t.secret)
		if len(tl.InputSchema) == 0 || string(tl.InputSchema) == "null" {
			tl.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		out = append(out, tl)
	}
	return out, nil
}

func stripHeaderMarks(schema json.RawMessage) json.RawMessage {
	if !strings.Contains(string(schema), "x-mcp-header") {
		return schema
	}
	var v any
	if json.Unmarshal(schema, &v) != nil {
		return schema
	}
	var strip func(any)
	strip = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			delete(x, "x-mcp-header")
			for _, c := range x {
				strip(c)
			}
		case []any:
			for _, c := range x {
				strip(c)
			}
		}
	}
	strip(v)
	b, err := json.Marshal(v)
	if err != nil {
		return schema
	}
	return b
}

// scrubError removes the credential from a server's refusal. Every other error
// of the client is the gateway's own text.
func scrubError(err error, secret string) error {
	var se *serverError
	if !errors.As(err, &se) {
		return err
	}
	msg := scrubString(se.message, secretForms(secret))
	if len(msg) > 500 {
		msg = strings.ToValidUTF8(msg[:500], "")
	}
	return &serverError{status: se.status, code: se.code, message: msg}
}

// tools lists every tool of the key's servers under its prefixed name. A server
// that fails is left out, so the others stay usable.
func (g *Gateway) tools(ctx context.Context, keyID string) []Tool {
	servers := g.dp.MCPServers(keyID)
	lists := make([][]Tool, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lists[i], _ = g.serverTools(ctx, s)
		}()
	}
	wg.Wait()
	all := []Tool{}
	for i, list := range lists {
		for _, t := range list {
			t.Name = servers[i].Slug + nameSep + t.Name
			all = append(all, t)
		}
	}
	return all
}

func (g *Gateway) server(keyID, serverID string) (*snapshot.MCPServer, error) {
	servers := g.dp.MCPServers(keyID)
	i := slices.IndexFunc(servers, func(s *snapshot.MCPServer) bool { return s.ID == serverID })
	if i < 0 {
		return nil, ErrUnknownTool
	}
	return servers[i], nil
}

// ServerTools lists the tools of one server the key was given, under the
// server's own names.
func (g *Gateway) ServerTools(ctx context.Context, keyID, serverID string) ([]Tool, error) {
	s, err := g.server(keyID, serverID)
	if err != nil {
		return nil, err
	}
	return g.serverTools(ctx, s)
}

// Describe reads one tool of a registered server, scrubbed, for the skill
// tools library (WI-68). It runs no tool.
func (g *Gateway) Describe(ctx context.Context, address, header string, secret secrets.Secret, tool string) (Tool, error) {
	tools, err := g.serverTools(ctx, &snapshot.MCPServer{URL: address, AuthHeader: header, Secret: secret})
	if err != nil {
		return Tool{}, err
	}
	i := slices.IndexFunc(tools, func(t Tool) bool { return t.Name == tool })
	if i < 0 {
		return Tool{}, ErrUnknownTool
	}
	return tools[i], nil
}

// Call runs a tool of one server as a key: the key must have been given the
// server and be admitted, and the guardrails see the arguments and the result.
// The result is the server's tools/call result, scrubbed of its credential. A
// server that fails gives a result with isError set.
func (g *Gateway) Call(ctx context.Context, keyID, serverID, tool, metadata string, args json.RawMessage) (json.RawMessage, error) {
	s, err := g.server(keyID, serverID)
	if err != nil {
		return nil, err
	}
	return g.run(ctx, keyID, s, tool, metadata, args)
}

func (g *Gateway) run(ctx context.Context, keyID string, s *snapshot.MCPServer, tool, metadata string, args json.RawMessage) (json.RawMessage, error) {
	if !toolName.MatchString(tool) {
		return nil, ErrUnknownTool
	}
	use, err := g.dp.BeginTool(keyID, metadata)
	if err != nil {
		return nil, err
	}
	defer use.Done()
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	if args, err = use.Arguments(ctx, args); err != nil {
		return nil, err
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	t := targetOf(s)
	res, err := g.client.call(ctx, t, tool, args)
	failed := err != nil
	if failed {
		err = scrubError(err, t.secret)
		res = toolFailure(err.Error())
	} else {
		var head struct {
			ResultType string `json:"resultType"`
		}
		switch {
		case json.Unmarshal(res, &head) != nil:
			res, failed = toolFailure(errReply.Error()), true
		case head.ResultType == "input_required":
			res, failed = toolFailure("the tool asked for input, which the gateway does not support"), true
		}
	}
	// Ids and names only: never arguments, results or credentials.
	g.log.InfoContext(ctx, "mcp tool call", "trace_id", dataplane.TraceID(ctx), "key_id", keyID,
		"server", s.Slug, "tool", scrubString(tool, secretForms(t.secret)), "failed", failed, "duration_ms", time.Since(start).Milliseconds())
	return use.Result(ctx, scrubJSON(res, t.secret))
}

func toolFailure(message string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": message}}})
	return b
}

// sameOrigin refuses a browser page of another site (DNS rebinding).
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

func reply(w http.ResponseWriter, status int, id json.RawMessage, result any, e *rpcError) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	out := rpcResponse{JSONRPC: "2.0", ID: id, Error: e}
	if e == nil {
		b, err := json.Marshal(result)
		if err != nil {
			status, out.Error = http.StatusInternalServerError, &rpcError{Code: codeInternal, Message: "internal error"}
		}
		out.Result = b
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

func refuse(w http.ResponseWriter, status int, id json.RawMessage, code int, message string) {
	reply(w, status, id, nil, &rpcError{Code: code, Message: message})
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		refuse(w, http.StatusForbidden, nil, codeInvalidRequest, "origin not allowed")
		return
	}
	caller, ok := g.dp.Authenticate(w, r)
	if !ok {
		return
	}
	// No GET stream and no sessions.
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		refuse(w, http.StatusMethodNotAllowed, nil, codeInvalidRequest, "use POST")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	if err != nil {
		refuse(w, http.StatusRequestEntityTooLarge, nil, codeInvalidRequest, "the request is too large or cannot be read")
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
		refuse(w, http.StatusBadRequest, nil, codeParse, "expected one JSON-RPC 2.0 request")
		return
	}
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	meta, _ := req.Params["_meta"].(map[string]any)
	version, _ := meta[metaVersion].(string)
	if version == "" && r.Header.Get(headerVersion) != modernVersion {
		g.serveLegacy(w, r, caller, req)
		return
	}
	g.serveModern(w, r, caller, req, version)
}

func (g *Gateway) serveModern(w http.ResponseWriter, r *http.Request, caller dataplane.Caller, req rpcRequest, version string) {
	mismatch := func() {
		refuse(w, http.StatusBadRequest, req.ID, codeHeaderMismatch, "Header mismatch: the MCP headers must repeat the request body")
	}
	switch {
	case r.Header.Get(headerVersion) != version:
		mismatch()
		return
	case version != modernVersion:
		data, _ := json.Marshal(map[string]any{"supported": append([]string{modernVersion}, legacyVersions...), "requested": version})
		reply(w, http.StatusBadRequest, req.ID, nil, &rpcError{Code: codeUnsupportedVersion, Message: "Unsupported protocol version", Data: data})
		return
	case r.Header.Get(headerMethod) != req.Method:
		mismatch()
		return
	}
	complete := func(result map[string]any) {
		result["resultType"] = "complete"
		reply(w, http.StatusOK, req.ID, result, nil)
	}
	switch req.Method {
	case "server/discover":
		complete(map[string]any{
			"supportedVersions": []string{modernVersion}, "capabilities": map[string]any{"tools": map[string]any{}},
			"_meta": map[string]any{metaServer: implementation}, "ttlMs": 0, "cacheScope": "private",
		})
	case "tools/list":
		complete(map[string]any{"tools": g.tools(r.Context(), caller.KeyID), "ttlMs": 0, "cacheScope": "private"})
	case "tools/call":
		name, _ := req.Params["name"].(string)
		if decodeHeader(r.Header.Get(headerName)) != name {
			mismatch()
			return
		}
		if res, ok := g.toolsCall(w, r, caller, req); ok {
			complete(res)
		}
	default:
		refuse(w, http.StatusNotFound, req.ID, codeMethodNotFound, "Method not found")
	}
}

func (g *Gateway) serveLegacy(w http.ResponseWriter, r *http.Request, caller dataplane.Caller, req rpcRequest) {
	ok := func(result any) { reply(w, http.StatusOK, req.ID, result, nil) }
	switch req.Method {
	case "initialize":
		v, _ := req.Params["protocolVersion"].(string)
		if !slices.Contains(legacyVersions, v) {
			v = legacyVersion
		}
		ok(map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": implementation})
	case "ping":
		ok(map[string]any{})
	case "tools/list":
		ok(map[string]any{"tools": g.tools(r.Context(), caller.KeyID)})
	case "tools/call":
		if res, done := g.toolsCall(w, r, caller, req); done {
			ok(res)
		}
	default:
		refuse(w, http.StatusOK, req.ID, codeMethodNotFound, "Method not found")
	}
}

// toolsCall runs a tools/call. When it returns false it has already replied.
func (g *Gateway) toolsCall(w http.ResponseWriter, r *http.Request, caller dataplane.Caller, req rpcRequest) (map[string]any, bool) {
	name, _ := req.Params["name"].(string)
	slug, tool, found := strings.Cut(name, nameSep)
	servers := g.dp.MCPServers(caller.KeyID)
	i := slices.IndexFunc(servers, func(s *snapshot.MCPServer) bool { return s.Slug == slug })
	var args json.RawMessage
	if a, ok := req.Params["arguments"]; ok && a != nil {
		if _, object := a.(map[string]any); !object {
			refuse(w, http.StatusOK, req.ID, codeInvalidParams, "arguments must be an object")
			return nil, false
		}
		args, _ = json.Marshal(a)
	}
	var res json.RawMessage
	err := ErrUnknownTool
	if found && i >= 0 {
		res, err = g.run(r.Context(), caller.KeyID, servers[i], tool, r.Header.Get("x-gw-metadata"), args)
	}
	switch {
	case errors.Is(err, ErrUnknownTool):
		// The same answer for a server that exists but was not given.
		refuse(w, http.StatusOK, req.ID, codeInvalidParams, "Unknown tool")
	case errors.Is(err, dataplane.ErrToolRateLimited):
		w.Header().Set("Retry-After", "1")
		refuse(w, http.StatusTooManyRequests, req.ID, codeServer, "rate limit exceeded")
	case errors.Is(err, dataplane.ErrToolMetadata):
		refuse(w, http.StatusOK, req.ID, codeServer, "required metadata is missing or invalid (x-gw-metadata)")
	case errors.Is(err, dataplane.ErrToolBlocked):
		refuse(w, http.StatusOK, req.ID, codeServer, "blocked by a guardrail")
	case err != nil:
		refuse(w, http.StatusOK, req.ID, codeServer, "the key may not make this call")
	default:
		var out map[string]any
		if json.Unmarshal(res, &out) != nil || out == nil {
			refuse(w, http.StatusOK, req.ID, codeInternal, errReply.Error())
			return nil, false
		}
		return out, true
	}
	return nil, false
}
