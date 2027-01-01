package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/benchmark"
	"github.com/zapway/zapway/internal/datasets"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/postgres/pgtest"
)

// TestMasterKeyRotation is WI-046's "done when": credentials written with the
// old key work during the rotation, and after re-encryption the gateway runs
// with only the new one. No output carries a secret.
func TestMasterKeyRotation(t *testing.T) {
	for _, backend := range []string{backendSQLite, backendPostgres} {
		t.Run(backend, func(t *testing.T) {
			env := map[string]string{}
			dbPath := filepath.Join(t.TempDir(), "gw.db")
			if backend == backendPostgres {
				env["GW_DATABASE_URL"] = pgtest.DSN(t)
			}
			testRotation(t, dbPath, env)
		})
	}
}

func testRotation(t *testing.T, dbPath string, base map[string]string) {
	t.Helper()
	const apiKey = "sk-test-not-a-real-key" //nolint:gosec // G101: a fake provider key
	oldKey := testMasterKey()
	newKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	thirdKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))

	cipherFor := func(keys ...string) *secrets.Cipher {
		var parsed []secrets.MasterKey
		for _, k := range keys {
			mk, err := secrets.ParseMasterKey(k)
			if err != nil {
				t.Fatal(err)
			}
			parsed = append(parsed, mk)
		}
		c, err := secrets.NewCipher(parsed[0], parsed[1:]...)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	withStore := func(fn func(st configStore)) {
		cfg, _, err := parseConfig([]string{"-db-path", dbPath}, func(k string) string { return base[k] }, &strings.Builder{})
		if err != nil {
			t.Fatal(err)
		}
		st, _, err := openStore(t.Context(), cfg, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		fn(st)
	}

	// Two credentials under the old key: one with the pre-rotation "v1" header
	// and one disabled.
	var providerID string
	var written []string
	add := func(st store.Store, c *secrets.Cipher, legacy, enabled bool) {
		id := store.NewID(store.PrefixCredential)
		ct, err := c.Encrypt(secrets.NewSecret(apiKey), secrets.CredentialAAD(id))
		if err != nil {
			t.Fatal(err)
		}
		version := c.KeyVersion()
		if legacy {
			_, body, _ := strings.Cut(ct, ":")
			ct, version = "v1:"+body, secrets.LegacyKeyVersion
		}
		if _, err := st.CreateCredential(t.Context(), store.ProviderCredential{ID: id, ProviderID: providerID, Label: id, Ciphertext: ct, KeyVersion: version, Weight: 3, Enabled: enabled}); err != nil {
			t.Fatal(err)
		}
		written = append(written, ct)
	}
	withStore(func(st configStore) {
		org, err := st.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"})
		if err != nil {
			t.Fatal(err)
		}
		prov, err := st.CreateProvider(t.Context(), store.Provider{OrgID: org.ID, Slug: "openai", Type: "openai", Name: "OpenAI", BaseURL: "https://api.example.test", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		providerID = prov.ID
		add(st, cipherFor(oldKey), true, true)
		add(st, cipherFor(oldKey), false, false)
		add(st, cipherFor(oldKey), false, true)
		// A dataset (WI-76) is rotated with them.
		team, err := st.CreateTeam(t.Context(), store.Team{OrgID: org.ID, Slug: "core", Name: "Core"})
		if err != nil {
			t.Fatal(err)
		}
		ds, err := st.CreateDataset(t.Context(), store.Dataset{OrgID: org.ID, TeamID: team.ID, Name: "set", CreatedBy: "u"})
		if err != nil {
			t.Fatal(err)
		}
		sealed, err := cipherFor(oldKey).Seal([]byte(`[{"prompt":"x"}]`), datasets.Label(ds.ID, 1))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.CreateDatasetVersion(t.Context(), store.DatasetVersion{DatasetID: ds.ID, Number: 1, AuthorID: "u", RowCount: 1, Bytes: 1, Rows: sealed}); err != nil {
			t.Fatal(err)
		}
		written = append(written, sealed)
		// And a benchmark (WI-77): its settings and one answer.
		id := store.NewID(store.PrefixBenchmark)
		seal := func(v, label string) string {
			out, err := cipherFor(oldKey).Seal([]byte(v), label)
			if err != nil {
				t.Fatal(err)
			}
			written = append(written, out)
			return out
		}
		run, err := st.CreateBenchmark(t.Context(), store.Benchmark{ID: id, OrgID: org.ID, TeamID: team.ID, DatasetID: ds.ID,
			DatasetVersion: 1, KeyID: "k", CreatedBy: "u", Settings: seal("{}", benchmark.Label(id))}, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveBenchmarkResult(t.Context(), store.BenchmarkResult{BenchmarkID: run.ID, Status: store.ResultDone,
			Answer: seal("a", benchmark.Label(id, 0, 0))}); err != nil {
			t.Fatal(err)
		}
	})

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	var output strings.Builder
	gateway := func(current, previous string, wantCode int, wantLog string, extra ...string) {
		t.Helper()
		getenv := func(k string) string {
			switch k {
			case "GW_MASTER_KEY":
				return current
			case "GW_MASTER_KEY_PREVIOUS":
				return previous
			}
			return base[k]
		}
		args := append([]string{"-log-format", "text", "-data-addr", "127.0.0.1:0", "-admin-addr", "127.0.0.1:0", "-db-path", dbPath}, extra...)
		var stdout, stderr bytes.Buffer
		ctx := cancelled // a server run starts, then shuts down at once
		if len(extra) > 0 {
			ctx = t.Context()
		}
		if code := run(ctx, args, getenv, &stdout, &stderr); code != wantCode {
			t.Fatalf("exit code = %d, want %d\nstderr: %s", code, wantCode, stderr.String())
		}
		if !strings.Contains(stderr.String(), wantLog) {
			t.Errorf("stderr missing %q:\n%s", wantLog, stderr.String())
		}
		output.WriteString(stdout.String() + stderr.String())
	}
	// checkAll asserts every credential opens with these keys alone and returns
	// how many are under the current one.
	checkAll := func(keys ...string) (current int) {
		c := cipherFor(keys...)
		withStore(func(st configStore) {
			creds, err := st.ListAllCredentials(t.Context())
			if err != nil || len(creds) == 0 {
				t.Fatalf("list: %d credentials, %v", len(creds), err)
			}
			for _, cr := range creds {
				got, err := c.Decrypt(cr.Ciphertext, secrets.CredentialAAD(cr.ID))
				if err != nil || got.Reveal() != apiKey {
					t.Errorf("credential %s does not open: %v", cr.ID, err)
				}
				if cr.Weight != 3 {
					t.Errorf("credential %s weight = %d, want 3", cr.ID, cr.Weight)
				}
				if cr.KeyVersion == c.KeyVersion() {
					current++
				}
			}
		})
		return current
	}

	// During the rotation both keys serve: the old rows load into the snapshot.
	gateway(newKey, oldKey, 0, "gateway started")
	if strings.Contains(output.String(), "credential dropped") || strings.Contains(output.String(), "issues=1") {
		t.Errorf("credentials were dropped during rotation:\n%s", output.String())
	}
	if n := checkAll(newKey, oldKey); n != 0 {
		t.Errorf("%d credentials already current before re-encryption", n)
	}

	// The wrong previous key changes nothing.
	gateway(newKey, thirdKey, 1, "nothing was changed", "-reencrypt-credentials")
	checkAll(oldKey)

	gateway(newKey, oldKey, 0, "reencrypted=6 total=6", "-reencrypt-credentials")
	gateway(newKey, oldKey, 0, "reencrypted=0 total=6", "-reencrypt-credentials")
	if n := checkAll(newKey); n != 3 {
		t.Errorf("%d credentials under the new key, want 3", n)
	}
	gateway(newKey, "", 0, "issues=0")
	withStore(func(st configStore) {
		versions, err := st.ListAllDatasetVersions(t.Context())
		if err != nil || len(versions) != 1 {
			t.Fatalf("dataset versions: %d, %v", len(versions), err)
		}
		v := versions[0]
		if _, err := datasets.Open(cipherFor(newKey), v.Rows, datasets.Label(v.DatasetID, v.Number)); err != nil {
			t.Errorf("dataset rows do not open under the new key: %v", err)
		}
		runs, err := st.ListAllBenchmarks(t.Context())
		if err != nil || len(runs) != 1 {
			t.Fatalf("benchmarks: %d, %v", len(runs), err)
		}
		if _, err := cipherFor(newKey).Open(runs[0].Settings, benchmark.Label(runs[0].ID)); err != nil {
			t.Errorf("benchmark settings do not open under the new key: %v", err)
		}
		results, err := st.ListAllBenchmarkResults(t.Context())
		if err != nil || len(results) != 1 {
			t.Fatalf("benchmark results: %d, %v", len(results), err)
		}
		if _, err := cipherFor(newKey).Open(results[0].Answer, benchmark.Label(runs[0].ID, 0, 0)); err != nil {
			t.Errorf("benchmark answer does not open under the new key: %v", err)
		}
	})

	secretValues := append([]string{apiKey, oldKey, newKey, thirdKey}, written...)
	withStore(func(st configStore) {
		creds, err := st.ListAllCredentials(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, cr := range creds {
			secretValues = append(secretValues, cr.Ciphertext)
		}
	})
	for _, s := range secretValues {
		if strings.Contains(output.String(), s) {
			t.Errorf("output leaks secret material")
		}
	}
}

func TestReencryptRefusesBadInput(t *testing.T) {
	key := testMasterKey()
	missing := filepath.Join(t.TempDir(), "nope.db")
	for _, tt := range []struct {
		name, current, previous string
		wantCode                int
		want                    string
	}{
		{"no master key", "", "", 1, "GW_MASTER_KEY is not set"},
		{"missing database", key, "", 1, "database file does not exist"},
		{"previous without current", "", key, 2, "without GW_MASTER_KEY"},
		{"previous equals current", key, key, 2, "is the same as"},
		{"malformed previous", key, "not-a-key", 2, "GW_MASTER_KEY_PREVIOUS"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			getenv := func(k string) string {
				switch k {
				case "GW_MASTER_KEY":
					return tt.current
				case "GW_MASTER_KEY_PREVIOUS":
					return tt.previous
				}
				return ""
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"-reencrypt-credentials", "-db-path", missing}, getenv, &stdout, &stderr)
			if code != tt.wantCode || !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("code = %d, want %d with %q\nstderr: %s", code, tt.wantCode, tt.want, stderr.String())
			}
			if strings.Contains(stderr.String(), key) || strings.Contains(stderr.String(), "not-a-key") {
				t.Error("output leaks a key")
			}
		})
	}
}
