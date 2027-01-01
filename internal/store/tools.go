package store

import (
	"context"
	"time"
)

// PrefixTool starts a tool id.
const PrefixTool = "tool"

// ToolKind says how a stored tool is carried out.
type ToolKind string

// A web tool calls one fixed address; an MCP tool is one tool of a registered
// MCP server.
const (
	ToolWeb ToolKind = "web"
	ToolMCP ToolKind = "mcp"
)

// ToolStatus is the approval state of a stored tool.
type ToolStatus string

// A proposed tool is pending until an administrator decides. Any change of its
// definition makes it pending again.
const (
	ToolPending  ToolStatus = "pending"
	ToolApproved ToolStatus = "approved"
	ToolRejected ToolStatus = "rejected"
)

// Tool is one thing a skill may do (WI-68). Secret is the sealed credential
// sent in AuthHeader, or "".
type Tool struct {
	ID, OrgID, Name      string
	Kind                 ToolKind
	Description          string
	InputSchema          string // JSON Schema
	Method, URL          string // web
	AuthHeader, Secret   string // web
	MCPServerID, MCPTool string // mcp
	Status               ToolStatus
	Note                 string
	ProposedBy           string
	DecidedBy            string
	// Revision rises on every change of the definition.
	Revision             int
	CreatedAt, UpdatedAt time.Time
	DecidedAt            time.Time // zero until decided
}

// Tools keeps the proposed and approved tools. Writes emit no change signal:
// only background work reads them.
type Tools interface {
	CreateTool(ctx context.Context, t Tool) (Tool, error)
	GetTool(ctx context.Context, id string) (Tool, error)
	ListTools(ctx context.Context, orgID string) ([]Tool, error)
	// ListAllTools lists every org's tools, for key rotation.
	ListAllTools(ctx context.Context) ([]Tool, error)
	// UpdateTool rewrites the definition and status of t.ID when it is still at
	// t.Revision, and reports whether it was. The name and kind never change.
	UpdateTool(ctx context.Context, t Tool) (bool, error)
	// SetToolStatus records a decision on the revision t.Revision.
	SetToolStatus(ctx context.Context, t Tool) (bool, error)
	// SetToolSecret replaces the sealed credential only.
	SetToolSecret(ctx context.Context, id, secret string) error
	DeleteTool(ctx context.Context, id string) error
}
