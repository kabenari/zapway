// Command seed is dev-only tooling that makes "a request through a virtual key"
// possible without a running gateway. The admin API (POST /api/v1/providers,
// /models and /keys, see the README) now does the same through a live gateway;
// seed stays for offline setup on a stopped one. It writes one
// org, one openai-compatible provider, one model and one virtual key straight
// into the SQLite file, then prints the plaintext key once on stdout.
//
// Run it while no gateway is using the file, then (re)start the gateway: change
// notification is in-process, so a running gateway will not see the new rows.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "seed: %v\n", err)
		os.Exit(1)
	}
}

// result is what a successful run created.
type result struct {
	Key  string // plaintext virtual key; shown once
	Slug string // "<provider>/<model>", the model name to send
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	var (
		dbPath   = fs.String("db", "data/zapway.db", "SQLite database file")
		baseURL  = fs.String("base-url", "http://localhost:11434/v1", "provider base URL, including /v1 (the adapter appends /chat/completions)")
		model    = fs.String("model", "llama3.2", "upstream model name; also the gateway-side model name")
		provSlug = fs.String("provider", "ollama", "provider slug")
		orgSlug  = fs.String("org", "default", "org slug (created if missing)")
		keyEnv   = fs.String("api-key-env", "", "name of an env var holding the provider API key (needs GW_MASTER_KEY)")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	res, err := seed(ctx, getenv, *dbPath, *baseURL, *model, *provSlug, *orgSlug, *keyEnv)
	if err != nil {
		return err
	}
	// The key goes to stdout only, once. Nothing else prints it.
	_, _ = fmt.Fprintf(stdout, "key:   %s\nmodel: %s\n", res.Key, res.Slug)
	return nil
}

func seed(ctx context.Context, getenv func(string) string, dbPath, baseURL, model, provSlug, orgSlug, keyEnv string) (result, error) {
	var cipher *secrets.Cipher
	var apiKey string
	if keyEnv != "" {
		apiKey = getenv(keyEnv)
		if apiKey == "" {
			return result{}, fmt.Errorf("-api-key-env %s: variable is empty", keyEnv)
		}
		mk, err := secrets.ParseMasterKey(getenv("GW_MASTER_KEY"))
		if err != nil {
			return result{}, fmt.Errorf("GW_MASTER_KEY: %w", err)
		}
		if cipher, err = secrets.NewCipher(mk); err != nil {
			return result{}, fmt.Errorf("cipher: %w", err)
		}
	}

	st, err := sqlite.Open(ctx, sqlite.Options{Path: dbPath})
	if err != nil {
		return result{}, fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = st.Close() }()

	org, err := st.GetOrgBySlug(ctx, orgSlug)
	if errors.Is(err, store.ErrNotFound) {
		org, err = st.CreateOrg(ctx, store.Org{Slug: orgSlug, Name: orgSlug})
	}
	if err != nil {
		return result{}, fmt.Errorf("org: %w", err)
	}

	// auth_mode is the reserved settings key the data plane reads (plan Risk 2).
	mode := "none"
	if apiKey != "" {
		mode = "api_key"
	}
	settings, _ := json.Marshal(map[string]string{"auth_mode": mode})
	prov, err := st.CreateProvider(ctx, store.Provider{
		OrgID: org.ID, Slug: provSlug, Type: "openai-compatible", Name: provSlug,
		BaseURL: baseURL, Settings: settings, Enabled: true,
	})
	if err != nil {
		return result{}, fmt.Errorf("provider %q: %w", provSlug, err)
	}
	if _, err := st.CreateModel(ctx, store.Model{ProviderID: prov.ID, Name: model, UpstreamID: model, Enabled: true}); err != nil {
		return result{}, fmt.Errorf("model %q: %w", model, err)
	}
	if cipher != nil {
		id := store.NewID(store.PrefixCredential)
		ct, err := cipher.Encrypt(secrets.NewSecret(apiKey), secrets.CredentialAAD(id))
		if err != nil {
			return result{}, fmt.Errorf("encrypt credential: %w", err)
		}
		if _, err := st.CreateCredential(ctx, store.ProviderCredential{
			ID: id, ProviderID: prov.ID, Label: "seed", Ciphertext: ct, KeyVersion: cipher.KeyVersion(), Weight: 1, Enabled: true,
		}); err != nil {
			return result{}, fmt.Errorf("credential: %w", err)
		}
	}

	gk, err := secrets.GenerateKey()
	if err != nil {
		return result{}, err
	}
	key, err := st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: org.ID, Name: "seed", KeyHash: gk.Hash, KeyPrefix: gk.Prefix})
	if err != nil {
		return result{}, fmt.Errorf("virtual key: %w", err)
	}
	// A key without stated limits is refused; this local dev key states each as unlimited.
	limits := json.RawMessage(`{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`)
	if _, err := st.UpsertPolicy(ctx, store.ScopeKey, key.ID, limits); err != nil {
		return result{}, fmt.Errorf("key limits: %w", err)
	}
	return result{Key: gk.Plaintext.Reveal(), Slug: provSlug + "/" + model}, nil
}
