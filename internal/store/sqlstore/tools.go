package sqlstore

import (
	"context"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// Tools are not part of the config snapshot: no lock, no change signal.

func toolFrom(r sqlcgen.Tool) store.Tool {
	return store.Tool{ID: r.ID, OrgID: r.OrgID, Name: r.Name, Kind: store.ToolKind(r.Kind), Description: r.Description,
		InputSchema: r.InputSchema, Method: r.Method, URL: r.Url, AuthHeader: r.AuthHeader, Secret: r.Secret,
		MCPServerID: r.McpServerID, MCPTool: r.McpTool, Status: store.ToolStatus(r.Status), Note: r.Note,
		ProposedBy: r.ProposedBy, DecidedBy: r.DecidedBy, Revision: int(r.Revision), CreatedAt: fromMS(r.CreatedAt),
		UpdatedAt: fromMS(r.UpdatedAt), DecidedAt: fromMS(r.DecidedAt)}
}

// CreateTool implements store.Tools.
func (s *Store) CreateTool(ctx context.Context, t store.Tool) (store.Tool, error) {
	for field, v := range map[string]string{"org_id": t.OrgID, "name": t.Name, "kind": string(t.Kind), "proposed_by": t.ProposedBy} {
		if err := required(field, v); err != nil {
			return store.Tool{}, err
		}
	}
	t.ID, t.Revision, t.CreatedAt = idOr(t.ID, store.PrefixTool), 1, s.now()
	t.UpdatedAt = t.CreatedAt
	err := s.write(ctx, "create tool", false, func(q *sqlcgen.Queries) error {
		return q.CreateTool(ctx, sqlcgen.CreateToolParams{ID: t.ID, OrgID: t.OrgID, Name: t.Name, Kind: string(t.Kind),
			Description: t.Description, InputSchema: t.InputSchema, Method: t.Method, Url: t.URL, AuthHeader: t.AuthHeader,
			Secret: t.Secret, McpServerID: t.MCPServerID, McpTool: t.MCPTool, Status: string(t.Status),
			ProposedBy: t.ProposedBy, CreatedAt: t.CreatedAt.UnixMilli(), UpdatedAt: t.UpdatedAt.UnixMilli()})
	})
	if err != nil {
		return store.Tool{}, err
	}
	return t, nil
}

// GetTool implements store.Tools.
func (s *Store) GetTool(ctx context.Context, id string) (store.Tool, error) {
	row, err := s.r.GetTool(ctx, id)
	return one(s.d, "get tool", row, err, toolFrom)
}

// ListTools implements store.Tools.
func (s *Store) ListTools(ctx context.Context, orgID string) ([]store.Tool, error) {
	rows, err := s.r.ListTools(ctx, orgID)
	return many(s.d, "list tools", rows, err, toolFrom)
}

// ListAllTools implements store.Tools.
func (s *Store) ListAllTools(ctx context.Context) ([]store.Tool, error) {
	rows, err := s.r.ListAllTools(ctx)
	return many(s.d, "list all tools", rows, err, toolFrom)
}

// UpdateTool implements store.Tools.
func (s *Store) UpdateTool(ctx context.Context, t store.Tool) (bool, error) {
	n, err := s.jobRows(ctx, "update tool", func(q *sqlcgen.Queries) (int64, error) {
		return q.UpdateTool(ctx, sqlcgen.UpdateToolParams{Description: t.Description, InputSchema: t.InputSchema,
			Method: t.Method, Url: t.URL, AuthHeader: t.AuthHeader, Secret: t.Secret, McpServerID: t.MCPServerID,
			McpTool: t.MCPTool, Status: string(t.Status), UpdatedAt: s.now().UnixMilli(), ID: t.ID, Revision: int64(t.Revision)})
	})
	return n == 1, err
}

// SetToolStatus implements store.Tools.
func (s *Store) SetToolStatus(ctx context.Context, t store.Tool) (bool, error) {
	n, err := s.jobRows(ctx, "set tool status", func(q *sqlcgen.Queries) (int64, error) {
		return q.SetToolStatus(ctx, sqlcgen.SetToolStatusParams{Status: string(t.Status), Note: t.Note,
			DecidedBy: t.DecidedBy, DecidedAt: toMS(t.DecidedAt), ID: t.ID, Revision: int64(t.Revision)})
	})
	return n == 1, err
}

// SetToolSecret implements store.Tools.
func (s *Store) SetToolSecret(ctx context.Context, id, secret string) error {
	n, err := s.jobRows(ctx, "set tool secret", func(q *sqlcgen.Queries) (int64, error) {
		return q.SetToolSecret(ctx, sqlcgen.SetToolSecretParams{Secret: secret, ID: id})
	})
	if err == nil && n == 0 {
		return store.ErrNotFound
	}
	return err
}

// DeleteTool implements store.Tools.
func (s *Store) DeleteTool(ctx context.Context, id string) error {
	n, err := s.jobRows(ctx, "delete tool", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteTool(ctx, id) })
	if err == nil && n == 0 {
		return store.ErrNotFound
	}
	return err
}
