// Package mcp is the gateway's basic MCP proxy (WI-63): one Streamable HTTP
// endpoint that offers a virtual key the tools of the remote servers it was
// given, and the client that talks to those servers.
//
// Both eras of the protocol are spoken, towards clients and servers: the
// stateless revision 2026-07-28 and the initialize handshake of 2025-11-25 and
// earlier (modelcontextprotocol.io/specification). Only tools are proxied.
// Nothing of a call is stored.
package mcp

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// Protocol revisions.
const (
	modernVersion = "2026-07-28"
	legacyVersion = "2025-11-25"
)

var legacyVersions = []string{legacyVersion, "2025-06-18", "2025-03-26"}

const (
	metaVersion = "io.modelcontextprotocol/protocolVersion"
	metaClient  = "io.modelcontextprotocol/clientInfo"
	metaCaps    = "io.modelcontextprotocol/clientCapabilities"
	metaServer  = "io.modelcontextprotocol/serverInfo"

	headerVersion = "MCP-Protocol-Version"
	headerMethod  = "Mcp-Method"
	headerName    = "Mcp-Name"
	headerSession = "Mcp-Session-Id"
)

// JSON-RPC error codes.
const (
	codeParse              = -32700
	codeInvalidRequest     = -32600
	codeMethodNotFound     = -32601
	codeInvalidParams      = -32602
	codeInternal           = -32603
	codeServer             = -32000
	codeHeaderMismatch     = -32020
	codeUnsupportedVersion = -32022
)

var implementation = map[string]any{"name": "zapway", "version": "1"}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  map[string]any  `json:"params,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Tool is one tool a server offers. Its schemas and annotations are the
// server's own, untrusted JSON.
type Tool struct {
	Name         string          `json:"name"`
	Title        string          `json:"title,omitempty"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	Annotations  json.RawMessage `json:"annotations,omitempty"`
}

// The Base64 sentinel of header values that are not plain ASCII.
const b64Prefix, b64Suffix = "=?base64?", "?="

func encodeHeader(v string) string {
	plain := v == strings.TrimSpace(v) && !strings.HasPrefix(v, b64Prefix)
	for i := 0; plain && i < len(v); i++ {
		plain = v[i] >= 0x20 && v[i] <= 0x7e
	}
	if plain {
		return v
	}
	return b64Prefix + base64.StdEncoding.EncodeToString([]byte(v)) + b64Suffix
}

func decodeHeader(v string) string {
	rest, ok := strings.CutPrefix(v, b64Prefix)
	if !ok {
		return v
	}
	rest, ok = strings.CutSuffix(rest, b64Suffix)
	if !ok {
		return v
	}
	b, err := base64.StdEncoding.DecodeString(rest)
	if err != nil {
		return v
	}
	return string(b)
}
