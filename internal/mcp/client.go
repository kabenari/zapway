package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/netguard"
)

const (
	maxReply        = 4 << 20
	maxToolPages    = 10
	maxToolsPerList = 500
)

var (
	// errUnreachable covers every transport failure; its text never holds the
	// server's address or credential.
	errUnreachable = errors.New("the MCP server could not be reached")
	errReply       = errors.New("the MCP server sent a reply the gateway cannot read")
)

// serverError is a refusal by the server. Its message is the server's own text
// and is scrubbed before it is passed on.
type serverError struct {
	status  int
	code    int
	message string
	data    json.RawMessage
}

func (e *serverError) Error() string {
	if e.message != "" {
		return "the MCP server refused the request: " + e.message
	}
	return "the MCP server refused the request with HTTP " + strconv.Itoa(e.status)
}

// target is one remote server.
type target struct {
	url, header, secret string
}

type client struct{ http *http.Client }

func newClient(guard *netguard.Guard) *client {
	return &client{http: &http.Client{
		Transport: guard.Transport(10 * time.Second),
		// A redirect could carry the credential to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// conn is one operation's view of a server: modern until the server turns out
// to need the initialize handshake.
type conn struct {
	c       *client
	t       target
	legacy  bool
	version string
	session string
	id      int
}

// modernError reports whether a refusal is one only a modern server sends, so
// falling back to initialize would be wrong.
func modernError(e *serverError) bool {
	switch e.code {
	case codeHeaderMismatch, -32021:
		return true
	case codeUnsupportedVersion:
		var d struct {
			Supported []string `json:"supported"`
		}
		_ = json.Unmarshal(e.data, &d)
		return !slices.ContainsFunc(d.Supported, func(v string) bool { return slices.Contains(legacyVersions, v) })
	}
	return false
}

// request sends one JSON-RPC request and returns its result.
func (n *conn) request(ctx context.Context, method string, params map[string]any, header http.Header) (json.RawMessage, error) {
	if !n.legacy {
		p := map[string]any{"_meta": map[string]any{metaVersion: modernVersion, metaClient: implementation, metaCaps: map[string]any{}}}
		for k, v := range params {
			p[k] = v
		}
		res, err := n.send(ctx, method, p, header)
		var se *serverError
		if !errors.As(err, &se) || modernError(se) {
			return res, err
		}
		switch {
		case se.code == codeUnsupportedVersion, se.status == http.StatusBadRequest,
			se.status == http.StatusNotFound && se.code != codeMethodNotFound, se.status == http.StatusMethodNotAllowed,
			se.status == http.StatusOK && (se.code == codeMethodNotFound || se.code == codeServer || se.code == codeInvalidRequest):
		default:
			return nil, err
		}
		if err := n.initialize(ctx); err != nil {
			return nil, err
		}
	}
	return n.send(ctx, method, params, nil)
}

func (n *conn) initialize(ctx context.Context) error {
	n.legacy, n.version = true, ""
	res, err := n.send(ctx, "initialize", map[string]any{
		"protocolVersion": legacyVersion, "capabilities": map[string]any{}, "clientInfo": implementation,
	}, nil)
	if err != nil {
		return err
	}
	var out struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(res, &out) != nil || !slices.Contains(legacyVersions, out.ProtocolVersion) {
		return errReply
	}
	n.version = out.ProtocolVersion
	resp, err := n.post(ctx, rpcRequest{JSONRPC: "2.0", Method: "notifications/initialized"}, nil)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// close ends a legacy session; a server may refuse, which is fine.
func (n *conn) close(ctx context.Context) {
	if n.session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	req, err := n.newRequest(ctx, http.MethodDelete, nil)
	if err != nil {
		return
	}
	if resp, err := n.c.http.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}

func (n *conn) newRequest(ctx context.Context, method string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, n.t.url, bytes.NewReader(body))
	if err != nil {
		return nil, errUnreachable
	}
	if n.t.header != "" && n.t.secret != "" {
		req.Header.Set(n.t.header, n.t.secret)
	}
	if n.session != "" {
		req.Header.Set(headerSession, n.session)
	}
	if n.legacy && n.version != "" {
		req.Header.Set(headerVersion, n.version)
	}
	return req, nil
}

func (n *conn) post(ctx context.Context, msg rpcRequest, header http.Header) (*http.Response, error) {
	body, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	req, err := n.newRequest(ctx, http.MethodPost, body)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if !n.legacy {
		req.Header.Set(headerVersion, modernVersion)
		req.Header.Set(headerMethod, msg.Method)
		if name, ok := msg.Params["name"].(string); ok {
			req.Header.Set(headerName, encodeHeader(name))
		}
	}
	resp, err := n.c.http.Do(req)
	if err != nil {
		if errors.Is(err, netguard.ErrBlocked) {
			return nil, fmt.Errorf("%w: its address is not allowed", errUnreachable)
		}
		return nil, errUnreachable
	}
	return resp, nil
}

func (n *conn) send(ctx context.Context, method string, params map[string]any, header http.Header) (json.RawMessage, error) {
	n.id++
	id := strconv.Itoa(n.id)
	resp, err := n.post(ctx, rpcRequest{JSONRPC: "2.0", ID: json.RawMessage(id), Method: method, Params: params}, header)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if s := resp.Header.Get(headerSession); s != "" && method == "initialize" {
		n.session = s
	}
	reply, ok := readReply(resp, id)
	if ok && reply.Error != nil {
		return nil, &serverError{status: resp.StatusCode, code: reply.Error.Code, message: reply.Error.Message, data: reply.Error.Data}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &serverError{status: resp.StatusCode}
	}
	if !ok || len(reply.Result) == 0 {
		return nil, errReply
	}
	return reply.Result, nil
}

// readReply finds the response to id in a JSON body or an SSE stream. Other
// messages on a stream (progress, server requests) are ignored. A modern error
// about an unreadable request has no id.
func readReply(resp *http.Response, id string) (rpcResponse, bool) {
	body := io.LimitReader(resp.Body, maxReply)
	match := func(raw []byte) (rpcResponse, bool) {
		var r rpcResponse
		if json.Unmarshal(raw, &r) != nil || (r.Result == nil && r.Error == nil) {
			return r, false
		}
		return r, string(r.ID) == id || (r.Error != nil && (len(r.ID) == 0 || string(r.ID) == "null"))
	}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != "text/event-stream" {
		raw, err := io.ReadAll(body)
		if err != nil {
			return rpcResponse{}, false
		}
		return match(raw)
	}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), maxReply)
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			data = append(data, strings.TrimPrefix(v, " "))
			continue
		}
		if line == "" && len(data) > 0 {
			if r, ok := match([]byte(strings.Join(data, "\n"))); ok {
				return r, true
			}
			data = data[:0]
		}
	}
	if len(data) > 0 {
		return match([]byte(strings.Join(data, "\n")))
	}
	return rpcResponse{}, false
}

func (n *conn) listTools(ctx context.Context) ([]Tool, error) {
	var tools []Tool
	params := map[string]any{}
	for range maxToolPages {
		res, err := n.request(ctx, "tools/list", params, nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if json.Unmarshal(res, &page) != nil {
			return nil, errReply
		}
		tools = append(tools, page.Tools...)
		if page.NextCursor == "" || len(tools) >= maxToolsPerList {
			break
		}
		params = map[string]any{"cursor": page.NextCursor}
	}
	return tools[:min(len(tools), maxToolsPerList)], nil
}

func (c *client) tools(ctx context.Context, t target) ([]Tool, error) {
	n := &conn{c: c, t: t}
	defer n.close(ctx)
	return n.listTools(ctx)
}

// call runs one tool and returns the server's result.
func (c *client) call(ctx context.Context, t target, name string, args json.RawMessage) (json.RawMessage, error) {
	n := &conn{c: c, t: t}
	defer n.close(ctx)
	params := map[string]any{"name": name, "arguments": args}
	res, err := n.request(ctx, "tools/call", params, nil)
	// A modern server may want some arguments mirrored in headers (the tool's
	// x-mcp-header schema). Read the schema and send them.
	var se *serverError
	if !n.legacy && errors.As(err, &se) && se.code == codeHeaderMismatch {
		tools, lerr := n.listTools(ctx)
		if lerr != nil {
			return nil, lerr
		}
		i := slices.IndexFunc(tools, func(tl Tool) bool { return tl.Name == name })
		if i < 0 {
			return nil, err
		}
		header := http.Header{}
		paramHeaders(tools[i].InputSchema, args, header)
		return n.request(ctx, "tools/call", params, header)
	}
	return res, err
}

type schemaNode struct {
	Header     string                     `json:"x-mcp-header"`
	Properties map[string]json.RawMessage `json:"properties"`
}

// paramHeaders adds Mcp-Param-* headers for the arguments schema annotates,
// following "properties" only, as the specification does.
func paramHeaders(schema, value json.RawMessage, h http.Header) {
	var s schemaNode
	if json.Unmarshal(schema, &s) != nil {
		return
	}
	if s.Header != "" && validToken(s.Header) {
		var v any
		d := json.NewDecoder(bytes.NewReader(value))
		d.UseNumber()
		if d.Decode(&v) != nil {
			return
		}
		switch x := v.(type) {
		case string:
			h.Set("Mcp-Param-"+s.Header, encodeHeader(x))
		case bool:
			h.Set("Mcp-Param-"+s.Header, strconv.FormatBool(x))
		case json.Number:
			h.Set("Mcp-Param-"+s.Header, x.String())
		}
		return
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(value, &args) != nil {
		return
	}
	for name, sub := range s.Properties {
		if v, ok := args[name]; ok {
			paramHeaders(sub, v, h)
		}
	}
}

func validToken(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return r <= ' ' || r >= 0x7f || strings.ContainsRune(`"(),/:;<=>?@[\]{}`, r)
	})
}
