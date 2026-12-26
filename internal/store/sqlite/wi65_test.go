package sqlite

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

// rowsOf reads a query as strings.
func rowsOf(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out += fmt.Sprintln(vals...)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Upgrading to the policies schema changes no limit of any existing key, and
// shows each all-provider shared budget as a shared policy.
func TestUpgradeToPoliciesKeepsLimits(t *testing.T) {
	ctx := t.Context()
	db, err := openDB(filepath.Join(t.TempDir(), "gw.db"), defaultBusyTimeout, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	p, err := newProvider(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 11); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO orgs (id, slug, name, created_at, updated_at) VALUES ('o', 'o', 'o', 1, 1)`,
		`INSERT INTO providers (id, org_id, slug, type, name, base_url, settings, enabled, created_at, updated_at) VALUES ('p', 'o', 'p', 'openai', 'p', '', '{}', TRUE, 1, 1)`,
		`INSERT INTO virtual_keys (id, org_id, name, key_hash, key_prefix, metadata, disabled, expires_at, created_at, updated_at) VALUES ('k', 'o', 'k', 'h', 'gw-', '{}', FALSE, 0, 1, 1)`,
		`INSERT INTO policies (id, scope_type, scope_id, body, created_at, updated_at) VALUES ('pol', 'key', 'k', '{"allow":["a"],"rate_limits":{"rpm":1,"tpm":2}}', 1, 1)`,
		`INSERT INTO budgets (id, scope_type, scope_id, period, limit_nanousd, spent_nanousd, reset_at, created_at, updated_at) VALUES ('b', 'key', 'k', 'total', 50, 9, 0, 1, 1)`,
		`INSERT INTO shared_budgets (id, org_id, name, provider_id, created_at, updated_at) VALUES ('s', 'o', 'tier-1', NULL, 1, 1), ('t', 'o', 'one-provider', 'p', 1, 1)`,
		`INSERT INTO key_shared_budgets (key_id, budget_id) VALUES ('k', 's'), ('k', 't')`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	limits := []string{
		`SELECT * FROM policies ORDER BY id`, `SELECT * FROM budgets ORDER BY id`,
		`SELECT * FROM shared_budgets ORDER BY id`, `SELECT * FROM key_shared_budgets ORDER BY key_id, budget_id`,
		`SELECT id, name, key_hash, config_id, disabled, expires_at FROM virtual_keys ORDER BY id`,
	}
	before := map[string]string{}
	for _, q := range limits {
		before[q] = rowsOf(t, db, q)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	for _, q := range limits {
		if got := rowsOf(t, db, q); got != before[q] {
			t.Errorf("%s changed:\n%s\nwant\n%s", q, got, before[q])
		}
	}
	if got := rowsOf(t, db, `SELECT name, budget_mode, shared_budget_id, body FROM limit_policies`); got != "tier-1 shared s {}\n" {
		t.Errorf("limit policies = %q", got)
	}
	if got := rowsOf(t, db, `SELECT COUNT(*) FROM virtual_keys WHERE policy_id IS NOT NULL`); got != "0\n" {
		t.Errorf("keys put on a policy = %q", got)
	}
}
