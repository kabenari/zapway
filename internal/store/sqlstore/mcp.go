package sqlstore

import (
	"context"
	"fmt"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func mcpServerFrom(r sqlcgen.McpServer) store.MCPServer {
	return store.MCPServer{ID: r.ID, OrgID: r.OrgID, Slug: r.Slug, Name: r.Name, URL: r.Url, AuthHeader: r.AuthHeader,
		Secret: r.Secret, Enabled: r.Enabled, CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt)}
}

// CreateMCPServer implements store.MCPServers.
func (s *Store) CreateMCPServer(ctx context.Context, m store.MCPServer) (store.MCPServer, error) {
	if err := store.ValidateSlug(m.Slug); err != nil {
		return store.MCPServer{}, fmt.Errorf("create mcp server: %w", err)
	}
	for field, v := range map[string]string{"org_id": m.OrgID, "name": m.Name, "url": m.URL} {
		if err := required(field, v); err != nil {
			return store.MCPServer{}, fmt.Errorf("create mcp server: %w", err)
		}
	}
	now := s.now()
	var row sqlcgen.McpServer
	err := s.write(ctx, "create mcp server", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateMCPServer(ctx, sqlcgen.CreateMCPServerParams{ID: idOr(m.ID, store.PrefixMCPServer), OrgID: m.OrgID,
			Slug: m.Slug, Name: m.Name, Url: m.URL, AuthHeader: m.AuthHeader, Secret: m.Secret, Enabled: m.Enabled,
			CreatedAt: tsOr(m.CreatedAt, now), UpdatedAt: tsOr(m.UpdatedAt, now)})
		return err
	})
	if err != nil {
		return store.MCPServer{}, err
	}
	return mcpServerFrom(row), nil
}

// GetMCPServer implements store.MCPServers.
func (s *Store) GetMCPServer(ctx context.Context, id string) (store.MCPServer, error) {
	row, err := s.r.GetMCPServer(ctx, id)
	return one(s.d, "get mcp server", row, err, mcpServerFrom)
}

// ListMCPServers implements store.MCPServers.
func (s *Store) ListMCPServers(ctx context.Context) ([]store.MCPServer, error) {
	rows, err := s.r.ListMCPServers(ctx)
	return many(s.d, "list mcp servers", rows, err, mcpServerFrom)
}

// UpdateMCPServer implements store.MCPServers.
func (s *Store) UpdateMCPServer(ctx context.Context, m store.MCPServer) (store.MCPServer, error) {
	var row sqlcgen.McpServer
	err := s.write(ctx, "update mcp server", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateMCPServer(ctx, sqlcgen.UpdateMCPServerParams{Name: m.Name, Url: m.URL, AuthHeader: m.AuthHeader,
			Secret: m.Secret, Enabled: m.Enabled, UpdatedAt: s.now().UnixMilli(), ID: m.ID})
		return err
	})
	if err != nil {
		return store.MCPServer{}, err
	}
	return mcpServerFrom(row), nil
}

// DeleteMCPServer implements store.MCPServers.
func (s *Store) DeleteMCPServer(ctx context.Context, id string) error {
	return s.del(ctx, "delete mcp server", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteMCPServer(ctx, id) })
}

// ListMCPGrants implements store.MCPServers.
func (s *Store) ListMCPGrants(ctx context.Context) ([]store.MCPGrant, error) {
	rows, err := s.r.ListMCPGrants(ctx)
	return many(s.d, "list mcp grants", rows, err, func(r sqlcgen.McpGrant) store.MCPGrant {
		return store.MCPGrant{KeyID: r.KeyID, ServerID: r.ServerID}
	})
}

// SetKeyMCPServers implements store.MCPServers.
func (s *Store) SetKeyMCPServers(ctx context.Context, keyID string, serverIDs []string) error {
	return s.write(ctx, "set key mcp servers", true, func(q *sqlcgen.Queries) error {
		if err := q.DeleteKeyMCPGrants(ctx, keyID); err != nil {
			return err
		}
		for _, id := range serverIDs {
			if err := q.CreateMCPGrant(ctx, sqlcgen.CreateMCPGrantParams{KeyID: keyID, ServerID: id}); err != nil {
				return err
			}
		}
		return nil
	})
}
