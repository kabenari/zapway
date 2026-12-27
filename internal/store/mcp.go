package store

import (
	"context"
	"time"
)

// PrefixMCPServer starts an MCP server id.
const PrefixMCPServer = "mcp"

// MCPServer is a registered remote MCP server (WI-63). Secret is the sealed
// credential sent in AuthHeader, or "" for a server that needs none.
type MCPServer struct {
	ID, OrgID, Slug, Name, URL string
	AuthHeader, Secret         string
	Enabled                    bool
	CreatedAt, UpdatedAt       time.Time
}

// MCPGrant lets one key use one MCP server.
type MCPGrant struct{ KeyID, ServerID string }

// MCPServers keeps the registered servers and the keys' grants.
type MCPServers interface {
	CreateMCPServer(ctx context.Context, s MCPServer) (MCPServer, error)
	GetMCPServer(ctx context.Context, id string) (MCPServer, error)
	// ListMCPServers lists every org's servers, by org and slug.
	ListMCPServers(ctx context.Context) ([]MCPServer, error)
	// UpdateMCPServer rewrites everything but the id, org and slug.
	UpdateMCPServer(ctx context.Context, s MCPServer) (MCPServer, error)
	DeleteMCPServer(ctx context.Context, id string) error
	ListMCPGrants(ctx context.Context) ([]MCPGrant, error)
	// SetKeyMCPServers replaces the servers a key may use.
	SetKeyMCPServers(ctx context.Context, keyID string, serverIDs []string) error
}
