package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/mcp"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// MCPRunner tries a registered server's tools as a key, for the playground.
// *mcp.Gateway satisfies it.
type MCPRunner interface {
	ServerTools(ctx context.Context, keyID, serverID string) ([]mcp.Tool, error)
	Call(ctx context.Context, keyID, serverID, tool, metadata string, args json.RawMessage) (json.RawMessage, error)
	Chat(ctx context.Context, r mcp.ChatRequest) (mcp.ChatReply, error)
	// Describe reads one tool of a registered server, for the tools library.
	Describe(ctx context.Context, address, header string, secret secrets.Secret, tool string) (mcp.Tool, error)
}

const (
	mcpTimeout          = 3 * time.Minute
	defaultMCPHeader    = "Authorization"
	maxMCPServersPerKey = 50
)

type mcpServerDTO struct {
	ID         string    `json:"id"`
	Slug       string    `json:"slug"`
	Name       string    `json:"name"`
	URL        string    `json:"url"`
	AuthHeader string    `json:"auth_header"`
	HasSecret  bool      `json:"has_secret"`
	Enabled    bool      `json:"enabled"`
	CreatedAt  time.Time `json:"created_at"`
}

func toMCPServerDTO(s store.MCPServer) mcpServerDTO {
	return mcpServerDTO{ID: s.ID, Slug: s.Slug, Name: s.Name, URL: s.URL, AuthHeader: s.AuthHeader,
		HasSecret: s.Secret != "", Enabled: s.Enabled, CreatedAt: s.CreatedAt}
}

type keyMCPServerDTO struct {
	ID      string `json:"id"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

func (a *api) orgMCPServers(ctx context.Context, st store.Store) ([]store.MCPServer, error) {
	all, err := st.ListMCPServers(ctx)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	org := principalFrom(ctx).User.OrgID
	return slices.DeleteFunc(all, func(s store.MCPServer) bool { return s.OrgID != org }), nil
}

func (a *api) orgMCPServer(ctx context.Context, st store.Store, id string) (store.MCPServer, error) {
	s, err := st.GetMCPServer(ctx, id)
	if err != nil {
		return store.MCPServer{}, mapStoreError(opRead, err)
	}
	if s.OrgID != principalFrom(ctx).User.OrgID {
		return store.MCPServer{}, notFound()
	}
	return s, nil
}

func (a *api) listMCPServers(w http.ResponseWriter, r *http.Request) error {
	items, err := a.orgMCPServers(r.Context(), a.st)
	if err != nil {
		return err
	}
	page, err := paginate(items, func(x store.MCPServer) string { return x.ID }, r.URL.Query(),
		func(x store.MCPServer) any { return toMCPServerDTO(x) })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

// checkMCPURL refuses an address that could hold a secret or that the gateway
// may never dial. Names are checked again by resolved IP on every connection.
func (a *api) checkMCPURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(raw) > 2048 {
		return badRequest("url must be an absolute http(s) URL without credentials, query or fragment")
	}
	if err := a.guard.CheckHost(u.Hostname()); err != nil {
		return badRequest("url: " + err.Error())
	}
	return nil
}

// checkMCPHeader accepts a header the credential may travel in.
func checkMCPHeader(name string) error {
	token := name != "" && len(name) <= 100 && !strings.ContainsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
	})
	lower := strings.ToLower(name)
	if !token || lower == "host" || lower == "accept" || lower == "cookie" || strings.HasPrefix(lower, "content-") || strings.HasPrefix(lower, "mcp-") {
		return badRequest("auth_header must be a header name the gateway does not set itself")
	}
	return nil
}

// sealMCPSecret encrypts a server's credential, bound to the row and address.
func (a *api) sealMCPSecret(id, address string, secret secrets.Secret) (string, error) {
	v := secret.Reveal()
	if len(v) > 8<<10 || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r >= 0x7f }) {
		return "", badRequest("secret must be printable ASCII of at most 8 KiB")
	}
	if a.cipher == nil {
		return "", errNoMasterKey()
	}
	return a.cipher.Seal([]byte(v), snapshot.MCPSecretLabel(id, address))
}

type mcpServerRequest struct {
	Slug       *string         `json:"slug"`
	Name       *string         `json:"name"`
	URL        *string         `json:"url"`
	AuthHeader *string         `json:"auth_header"`
	Secret     *secrets.Secret `json:"secret"`
	Enabled    *bool           `json:"enabled"`
}

// apply writes the request's fields onto s. A stored credential is never sent
// to a new address: changing url needs the secret again.
func (a *api) applyMCP(s *store.MCPServer, req mcpServerRequest) error {
	moved := req.URL != nil && *req.URL != s.URL
	if req.Name != nil {
		s.Name = *req.Name
	}
	if s.Name == "" {
		s.Name = s.Slug
	}
	if !validLabel(s.Name, maxLabelLen) {
		return badRequest("name must be at most 120 characters without control characters")
	}
	if req.Enabled != nil {
		s.Enabled = *req.Enabled
	}
	if req.URL != nil {
		s.URL = *req.URL
	}
	if moved {
		if s.Secret != "" && req.Secret == nil {
			return badRequest("enter the secret again to change url")
		}
		if err := a.checkMCPURL(s.URL); err != nil {
			return err
		}
	}
	if req.AuthHeader != nil {
		s.AuthHeader = *req.AuthHeader
	}
	if req.Secret != nil {
		s.Secret = ""
		if req.Secret.Reveal() != "" {
			sealed, err := a.sealMCPSecret(s.ID, s.URL, *req.Secret)
			if err != nil {
				return err
			}
			s.Secret = sealed
		}
	}
	switch {
	case s.Secret == "":
		s.AuthHeader = ""
		return nil
	case s.AuthHeader == "":
		s.AuthHeader = defaultMCPHeader
	}
	return checkMCPHeader(s.AuthHeader)
}

func (a *api) createMCPServer(w http.ResponseWriter, r *http.Request) error {
	var req mcpServerRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Slug == nil || store.ValidateSlug(*req.Slug) != nil || strings.Contains(*req.Slug, "_") {
		return badRequest(slugHint + " and no '_'")
	}
	if req.URL == nil || *req.URL == "" {
		return badRequest("url is required")
	}
	ctx := r.Context()
	s := store.MCPServer{ID: store.NewID(store.PrefixMCPServer), OrgID: principalFrom(ctx).User.OrgID, Slug: *req.Slug, Enabled: true}
	if err := a.applyMCP(&s, req); err != nil {
		return err
	}
	out, err := a.st.CreateMCPServer(ctx, s)
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, toMCPServerDTO(out))
	return nil
}

func (a *api) updateMCPServer(w http.ResponseWriter, r *http.Request) error {
	var req mcpServerRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Slug != nil {
		return badRequest("slug cannot be changed")
	}
	ctx := r.Context()
	var out store.MCPServer
	err := a.st.InTx(ctx, func(tx store.Store) error {
		s, err := a.orgMCPServer(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := a.applyMCP(&s, req); err != nil {
			return err
		}
		if out, err = tx.UpdateMCPServer(ctx, s); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toMCPServerDTO(out))
	return nil
}

func (a *api) deleteMCPServer(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s, err := a.orgMCPServer(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteMCPServer(ctx, s.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type keyMCPServersDTO struct {
	Data []keyMCPServerDTO `json:"data"`
}

func (a *api) keyMCP(ctx context.Context, st store.Store, keyID string) (keyMCPServersDTO, error) {
	out := keyMCPServersDTO{Data: []keyMCPServerDTO{}}
	servers, err := a.orgMCPServers(ctx, st)
	if err != nil {
		return out, err
	}
	grants, err := st.ListMCPGrants(ctx)
	if err != nil {
		return out, mapStoreError(opRead, err)
	}
	for _, s := range servers {
		if slices.Contains(grants, store.MCPGrant{KeyID: keyID, ServerID: s.ID}) {
			out.Data = append(out.Data, keyMCPServerDTO{ID: s.ID, Slug: s.Slug, Name: s.Name, Enabled: s.Enabled})
		}
	}
	return out, nil
}

func (a *api) getKeyMCPServers(w http.ResponseWriter, r *http.Request) error {
	k, err := a.orgKey(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	out, err := a.keyMCP(r.Context(), a.st, k.ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (a *api) putKeyMCPServers(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		ServerIDs []string `json:"server_ids"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	slices.Sort(req.ServerIDs)
	req.ServerIDs = slices.Compact(req.ServerIDs)
	if len(req.ServerIDs) > maxMCPServersPerKey {
		return badRequest("a key may use at most 50 servers")
	}
	ctx := r.Context()
	var out keyMCPServersDTO
	err := a.st.InTx(ctx, func(tx store.Store) error {
		k, err := a.orgKey(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		for _, id := range req.ServerIDs {
			if _, err := a.orgMCPServer(ctx, tx, id); err != nil {
				return invalidReference("server_ids does not refer to an existing server")
			}
		}
		if err := tx.SetKeyMCPServers(ctx, k.ID, req.ServerIDs); err != nil {
			return mapStoreError(opWrite, err)
		}
		out, err = a.keyMCP(ctx, tx, k.ID)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// mayUseMCP checks the caller may spend as the key and prepares the long write.
func (a *api) mayUseMCP(w http.ResponseWriter, r *http.Request, keyID string) (context.Context, context.CancelFunc, error) {
	if _, err := a.orgKey(r.Context(), a.st, keyID); err != nil {
		return nil, nil, err
	}
	if a.mcp == nil {
		return nil, nil, apiError{Status: http.StatusServiceUnavailable, Code: codeUnavailable, Message: "the playground is not available"}
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(mcpTimeout + 10*time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), mcpTimeout)
	return ctx, cancel, nil
}

func mcpError(err error) error {
	status, code := http.StatusBadGateway, "mcp_error"
	switch {
	case errors.Is(err, mcp.ErrUnknownTool):
		return apiError{Status: http.StatusNotFound, Code: "mcp_not_granted", Message: "the key was not given that server or tool"}
	case errors.Is(err, dataplane.ErrKeyInactive):
		return apiError{Status: http.StatusConflict, Code: codeKeyInactive, Message: "the key is disabled or expired"}
	case errors.Is(err, dataplane.ErrToolRateLimited):
		status, code = http.StatusTooManyRequests, "rate_limited"
	case errors.Is(err, dataplane.ErrToolBlocked):
		status, code = http.StatusBadRequest, "content_blocked"
	case errors.Is(err, dataplane.ErrToolPolicy), errors.Is(err, dataplane.ErrToolMetadata):
		status = http.StatusBadRequest
	}
	// The mcp package's errors are its own text or scrubbed server text.
	return apiError{Status: status, Code: code, Message: err.Error()}
}

func (a *api) listPlaygroundTools(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	ctx, cancel, err := a.mayUseMCP(w, r, q.Get("key_id"))
	if err != nil {
		return err
	}
	defer cancel()
	tools, err := a.mcp.ServerTools(ctx, q.Get("key_id"), q.Get("server_id"))
	if err != nil {
		return mcpError(err)
	}
	if tools == nil {
		tools = []mcp.Tool{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": tools})
	return nil
}

func (a *api) callPlaygroundTool(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		KeyID     string          `json:"key_id"`
		ServerID  string          `json:"server_id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Metadata  string          `json:"metadata"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	var object map[string]any
	if len(req.Arguments) > 0 && json.Unmarshal(req.Arguments, &object) != nil {
		return badRequest("arguments must be an object")
	}
	ctx, cancel, err := a.mayUseMCP(w, r, req.KeyID)
	if err != nil {
		return err
	}
	defer cancel()
	res, err := a.mcp.Call(ctx, req.KeyID, req.ServerID, req.Name, req.Metadata, req.Arguments)
	if err != nil {
		return mcpError(err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
	return nil
}

func (a *api) runPlaygroundToolChat(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		KeyID    string            `json:"key_id"`
		ServerID string            `json:"server_id"`
		Model    string            `json:"model"`
		Messages []json.RawMessage `json:"messages"`
		Metadata string            `json:"metadata"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Model == "" || len(req.Messages) == 0 {
		return badRequest("model and messages are required")
	}
	ctx, cancel, err := a.mayUseMCP(w, r, req.KeyID)
	if err != nil {
		return err
	}
	defer cancel()
	res, err := a.mcp.Chat(ctx, mcp.ChatRequest{KeyID: req.KeyID, ServerID: req.ServerID, Model: req.Model,
		Messages: req.Messages, Metadata: req.Metadata, TraceID: traceIDFrom(r.Context())})
	if err != nil {
		return mcpError(err)
	}
	a.log.Info("playground tool chat", "trace_id", res.Event.TraceID, "user_id", principalFrom(r.Context()).User.ID,
		"key_id", req.KeyID, "server_id", req.ServerID, "outcome", string(res.Event.Outcome))
	if res.Status != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(res.Status)
		_, _ = w.Write(res.Error)
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": res.Message, "trace": toPlaygroundTrace(res.Event)})
	return nil
}
