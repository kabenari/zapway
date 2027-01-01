package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/mcp"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/tools"
)

// Tools library for skills (WI-68). Anyone who may spend can propose a tool; it
// does nothing until an administrator approves that exact revision. A tool's
// credential is write only.

const (
	maxTools = 200
	// maxProposed bounds what one member can have waiting.
	maxProposed     = 20
	maxToolDescribe = 1024
	toolBuiltin     = "builtin"
	emptySchema     = `{"type":"object","properties":{}}`
)

type toolDTO struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Description string `json:"description"`
	InputSchema string `json:"input_schema"`
	Status      string `json:"status"`
	// The fields below are empty unless the caller may see them.
	Method      string     `json:"method"`
	URL         string     `json:"url"`
	AuthHeader  string     `json:"auth_header"`
	HasSecret   bool       `json:"has_secret"`
	MCPServerID string     `json:"mcp_server_id"`
	MCPTool     string     `json:"mcp_tool"`
	Note        string     `json:"note"`
	ProposedBy  string     `json:"proposed_by"`
	Revision    int        `json:"revision"`
	UpdatedAt   *time.Time `json:"updated_at"`
}

// toToolDTO shows a tool's address to administrators, viewers and its proposer.
func toToolDTO(u store.User, t store.Tool) toolDTO {
	d := toolDTO{ID: t.ID, Name: t.Name, Kind: string(t.Kind), Description: t.Description, InputSchema: t.InputSchema,
		Status: string(t.Status), Note: t.Note, ProposedBy: t.ProposedBy, Revision: t.Revision, UpdatedAt: timeOrNil(t.UpdatedAt)}
	if u.Role != store.RoleMember || t.ProposedBy == u.ID {
		d.Method, d.URL, d.AuthHeader, d.HasSecret = t.Method, t.URL, t.AuthHeader, t.Secret != ""
		d.MCPServerID, d.MCPTool = t.MCPServerID, t.MCPTool
	}
	return d
}

func (a *api) orgTool(ctx context.Context, st store.Store, id string) (store.Tool, error) {
	t, err := st.GetTool(ctx, id)
	if err != nil {
		return store.Tool{}, mapStoreError(opRead, err)
	}
	if t.OrgID != principalFrom(ctx).User.OrgID {
		return store.Tool{}, notFound()
	}
	return t, nil
}

func (a *api) listTools(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := principalFrom(ctx).User
	all, err := a.st.ListTools(ctx, u.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	items := []toolDTO{}
	for _, b := range tools.Builtins() {
		items = append(items, toolDTO{ID: b.Name, Name: b.Name, Kind: toolBuiltin, Description: b.Description,
			InputSchema: string(b.Schema), Status: string(store.ToolApproved)})
	}
	for _, t := range all {
		items = append(items, toToolDTO(u, t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": items})
	return nil
}

func (a *api) listToolServers(w http.ResponseWriter, r *http.Request) error {
	servers, err := a.orgMCPServers(r.Context(), a.st)
	if err != nil {
		return err
	}
	items := []keyMCPServerDTO{}
	for _, s := range servers {
		items = append(items, keyMCPServerDTO{ID: s.ID, Slug: s.Slug, Name: s.Name, Enabled: s.Enabled})
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": items})
	return nil
}

type toolRequest struct {
	Name        string          `json:"name"`
	Kind        string          `json:"kind"`
	Description string          `json:"description"`
	InputSchema string          `json:"input_schema"`
	Method      string          `json:"method"`
	URL         string          `json:"url"`
	AuthHeader  string          `json:"auth_header"`
	Secret      *secrets.Secret `json:"secret"`
	MCPServerID string          `json:"mcp_server_id"`
	MCPTool     string          `json:"mcp_tool"`
}

// define writes the request onto t, whose ID, OrgID, Name and Kind are set.
func (a *api) define(ctx context.Context, t *store.Tool, req toolRequest) error {
	if req.Description != "" && (len(req.Description) > 4*maxToolDescribe || len([]rune(req.Description)) > maxToolDescribe) {
		return badRequest("description may be at most 1024 characters")
	}
	switch t.Kind {
	case store.ToolWeb:
		return a.defineWeb(t, req)
	case store.ToolMCP:
		return a.defineMCP(ctx, t, req)
	}
	return badRequest("kind must be web or mcp")
}

func (a *api) defineWeb(t *store.Tool, req toolRequest) error {
	if strings.TrimSpace(req.Description) == "" {
		return badRequest("description is required: it tells the model when to use the tool")
	}
	if req.Method != http.MethodGet && req.Method != http.MethodPost {
		return badRequest("method must be GET or POST")
	}
	if err := a.checkMCPURL(req.URL); err != nil {
		return err
	}
	if req.InputSchema == "" {
		req.InputSchema = emptySchema
	}
	if _, err := tools.Compile([]byte(req.InputSchema)); err != nil {
		return badRequest("input_schema: " + err.Error())
	}
	// A stored credential is never sent to a new address.
	if t.Secret != "" && req.URL != t.URL && req.Secret == nil {
		return badRequest("enter the secret again to change url")
	}
	t.Description, t.InputSchema, t.Method, t.URL = req.Description, req.InputSchema, req.Method, req.URL
	if req.Secret != nil {
		t.Secret = ""
		if v := req.Secret.Reveal(); v != "" {
			if len(v) > 8<<10 || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r >= 0x7f }) {
				return badRequest("secret must be printable ASCII of at most 8 KiB")
			}
			if a.cipher == nil {
				return errNoMasterKey()
			}
			sealed, err := a.cipher.Seal([]byte(v), tools.Label(t.ID, t.URL))
			if err != nil {
				return err
			}
			t.Secret = sealed
		}
	}
	if t.Secret == "" {
		t.AuthHeader = ""
		return nil
	}
	if t.AuthHeader = req.AuthHeader; t.AuthHeader == "" {
		t.AuthHeader = defaultMCPHeader
	}
	return checkMCPHeader(t.AuthHeader)
}

// defineMCP pins what the server says about one of its tools, so that what is
// approved is what a model is later told and checked against.
func (a *api) defineMCP(ctx context.Context, t *store.Tool, req toolRequest) error {
	if req.MCPServerID == "" || req.MCPTool == "" {
		return badRequest("mcp_server_id and mcp_tool are required")
	}
	s, err := a.orgMCPServer(ctx, a.st, req.MCPServerID)
	if err != nil {
		return invalidReference("mcp_server_id does not refer to an existing server")
	}
	if a.mcp == nil {
		return apiError{Status: http.StatusServiceUnavailable, Code: codeUnavailable, Message: "MCP is not available"}
	}
	var secret secrets.Secret
	if s.Secret != "" {
		if a.cipher == nil {
			return errNoMasterKey()
		}
		plain, err := a.cipher.Open(s.Secret, snapshot.MCPSecretLabel(s.ID, s.URL))
		if err != nil {
			return apiError{Status: http.StatusConflict, Code: "mcp_error", Message: "the server's credential cannot be opened"}
		}
		secret = secrets.NewSecret(string(plain))
	}
	found, err := a.mcp.Describe(ctx, s.URL, s.AuthHeader, secret, req.MCPTool)
	if errors.Is(err, mcp.ErrUnknownTool) {
		return badRequest("the server has no tool of that name")
	} else if err != nil {
		return mcpError(err)
	}
	if _, err := tools.Compile(found.InputSchema); err != nil {
		return badRequest("the server's input schema cannot be checked by the gateway: " + err.Error())
	}
	t.MCPServerID, t.MCPTool, t.InputSchema = s.ID, req.MCPTool, string(found.InputSchema)
	t.Description = req.Description
	if t.Description == "" {
		t.Description = found.Description
	}
	if r := []rune(t.Description); len(r) > maxToolDescribe {
		t.Description = string(r[:maxToolDescribe])
	}
	return nil
}

// decodeTool reads a tool request and lets a slow MCP server be waited for.
func (a *api) decodeTool(w http.ResponseWriter, r *http.Request) (toolRequest, error) {
	var req toolRequest
	err := decodeJSON(w, r, a.maxBody, &req)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
	return req, err
}

func (a *api) createTool(w http.ResponseWriter, r *http.Request) error {
	req, err := a.decodeTool(w, r)
	if err != nil {
		return err
	}
	if !tools.ValidName(req.Name) {
		return badRequest("name must be 1-64 of a-z, 0-9, '-' and '_', starting with a letter, and not a built-in tool's")
	}
	ctx := r.Context()
	u := principalFrom(ctx).User
	all, err := a.st.ListTools(ctx, u.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	waiting := 0
	for _, t := range all {
		if t.ProposedBy == u.ID && t.Status != store.ToolApproved {
			waiting++
		}
	}
	if len(all) >= maxTools || (u.Role != store.RoleAdmin && waiting >= maxProposed) {
		return badRequest("too many tools; delete some first")
	}
	t := store.Tool{ID: store.NewID(store.PrefixTool), OrgID: u.OrgID, Name: req.Name, Kind: store.ToolKind(req.Kind),
		Status: store.ToolPending, ProposedBy: u.ID}
	if err := a.define(ctx, &t, req); err != nil {
		return err
	}
	out, err := a.st.CreateTool(ctx, t)
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, toToolDTO(u, out))
	return nil
}

// mayChangeTool: an administrator changes any tool; others only their own that
// is not approved, so that nobody can take a shared tool away.
func mayChangeTool(u store.User, t store.Tool) error {
	switch {
	case u.Role == store.RoleAdmin:
		return nil
	case t.ProposedBy != u.ID:
		return notFound()
	case t.Status == store.ToolApproved:
		return forbidden("only an administrator may change an approved tool")
	}
	return nil
}

var errToolChanged = apiError{Status: http.StatusConflict, Code: "tool_changed", Message: "the tool changed; read it again"}

func (a *api) updateTool(w http.ResponseWriter, r *http.Request) error {
	req, err := a.decodeTool(w, r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	u := principalFrom(ctx).User
	t, err := a.orgTool(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := mayChangeTool(u, t); err != nil {
		return err
	}
	if (req.Name != "" && req.Name != t.Name) || (req.Kind != "" && req.Kind != string(t.Kind)) {
		return badRequest("name and kind cannot be changed")
	}
	if err := a.define(ctx, &t, req); err != nil {
		return err
	}
	// A changed tool waits for approval again.
	t.Status = store.ToolPending
	ok, err := a.st.UpdateTool(ctx, t)
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	if !ok {
		return errToolChanged
	}
	return a.writeTool(w, r, t.ID)
}

func (a *api) writeTool(w http.ResponseWriter, r *http.Request, id string) error {
	t, err := a.orgTool(r.Context(), a.st, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toToolDTO(principalFrom(r.Context()).User, t))
	return nil
}

func (a *api) deleteTool(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	t, err := a.orgTool(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := mayChangeTool(principalFrom(ctx).User, t); err != nil {
		return err
	}
	if err := a.st.DeleteTool(ctx, t.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *api) decideTool(w http.ResponseWriter, r *http.Request, to store.ToolStatus, from ...store.ToolStatus) error {
	var req struct {
		Revision int    `json:"revision"`
		Note     string `json:"note"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkText("note", req.Note, false); err != nil {
		return err
	}
	ctx := r.Context()
	t, err := a.orgTool(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	// The revision is the one the administrator read.
	if req.Revision != t.Revision {
		return errToolChanged
	}
	if !slices.Contains(from, t.Status) {
		return apiError{Status: http.StatusConflict, Code: "tool_state", Message: "the tool is " + string(t.Status)}
	}
	t.Status, t.Note, t.DecidedBy, t.DecidedAt = to, req.Note, principalFrom(ctx).User.ID, a.now()
	ok, err := a.st.SetToolStatus(ctx, t)
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	if !ok {
		return errToolChanged
	}
	return a.writeTool(w, r, t.ID)
}

func (a *api) approveTool(w http.ResponseWriter, r *http.Request) error {
	return a.decideTool(w, r, store.ToolApproved, store.ToolPending, store.ToolRejected)
}

// rejectTool refuses a proposal or withdraws an approval.
func (a *api) rejectTool(w http.ResponseWriter, r *http.Request) error {
	return a.decideTool(w, r, store.ToolRejected, store.ToolPending, store.ToolApproved)
}
