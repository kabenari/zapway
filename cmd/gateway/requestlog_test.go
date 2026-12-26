package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/requestlog"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/postgres/pgtest"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// The WI-29 "done when": bodies are stored only when policy allows. A real
// gateway with a Postgres request log beside its SQLite store serves one request
// per policy, and the table is read directly.
func TestGatewayStoresBodiesOnlyWhenPolicyAllows(t *testing.T) {
	const marker = "bodymarker-done-when"
	up := httptest.NewServer(http.HandlerFunc(fakeOpenAI))
	t.Cleanup(up.Close)

	for _, tc := range []struct {
		name, org, key string
		rows           int
	}{
		{"tracing off", "", "", 0},
		{"tracing on", "", `{"tracing":true}`, 1},
		{"zero retention at org", `{"zero_retention":true}`, `{"tracing":true}`, 0},
		{"zero retention at key", `{"tracing":true}`, `{"zero_retention":true}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := pgtest.DSN(t)
			ctx := t.Context()
			st, gk, keyID := seedGatewayStore(t, up.URL)
			orgs, err := st.ListOrgs(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []struct {
				scope    store.ScopeType
				id, body string
			}{{store.ScopeOrg, orgs[0].ID, tc.org}, {store.ScopeKey, keyID, tc.key}} {
				if p.body != "" {
					if p.scope == store.ScopeKey {
						// Keep the seeded limits beside the case's setting.
						p.body = strings.TrimSuffix(unlimitedKey, "}") + "," + strings.TrimPrefix(p.body, "{")
					}
					if _, err := st.UpsertPolicy(ctx, p.scope, p.id, json.RawMessage(p.body)); err != nil {
						t.Fatal(err)
					}
				}
			}
			mgr := snapshot.NewManager(st, nil, snapshot.Options{})
			if err := mgr.Start(ctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(mgr.Stop)
			sink, err := requestlog.Open(ctx, requestlog.Options{DSN: dsn})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sink.Close() })

			pipe := telemetry.New(st, telemetry.Options{Traces: sink})
			pipe.Start(context.Background())
			g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(), dataplane.Deps{
				Snapshots: mgr.Holder(), Providers: provider.Default(), Usage: pipe,
			}, admin.Deps{})
			if err := g.start(); err != nil {
				t.Fatalf("start: %v", err)
			}
			for _, extra := range []string{`}`, `,"stream":true}`} {
				body := `{"model":"ollama/llama3.2","messages":[{"role":"user","content":"` + marker + `"}]` + extra
				if code, resp := postChat(t, g.dataAddr(), gk.Plaintext.Reveal(), body); code != 200 {
					t.Fatalf("= %d %s", code, resp)
				}
			}
			sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := g.shutdown(sctx); err != nil {
				t.Fatal(err)
			}
			if err := pipe.Shutdown(sctx); err != nil {
				t.Fatal(err)
			}

			db, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var rows, withBody, withHeader int
			err = db.QueryRowContext(ctx, `SELECT count(*),
				count(*) FILTER (WHERE request_body LIKE '%' || $1 || '%' AND response_body <> ''),
				count(*) FILTER (WHERE r::text LIKE '%' || $2 || '%')
				FROM request_logs r`, marker, gk.Plaintext.Reveal()).Scan(&rows, &withBody, &withHeader)
			if err != nil {
				t.Fatal(err)
			}
			want := 2 * tc.rows // a plain and a streamed request
			if rows != want || withBody != want || withHeader != 0 {
				t.Fatalf("rows %d, with bodies %d, holding the key %d; want %d, %d, 0", rows, withBody, withHeader, want, want)
			}
		})
	}
}
