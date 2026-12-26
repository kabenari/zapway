package snapshot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// A backend satisfies the snapshot's source exactly when it satisfies store.Store.
var _ Source = store.Store(nil)

var buildNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func strp(s string) *string { return &s }

// baseData is a small two-org fixture. Credentials are added per test because
// they need a decrypter.
func baseData() fakeData {
	return fakeData{
		orgs: []store.Org{
			{ID: "org_1", Slug: "acme", Name: "Acme"},
			{ID: "org_2", Slug: "other", Name: "Other"},
		},
		teams: []store.Team{{ID: "team_1", OrgID: "org_1", Slug: "core", Name: "Core"}},
		configs: []store.Config{
			{ID: "cfg_1", OrgID: "org_1", Name: "default", Body: json.RawMessage(`{"strategy":"single"}`), Version: 3},
		},
		keys: []store.VirtualKey{
			{ID: "key_1", OrgID: "org_1", Name: "k1", KeyHash: "hash1", KeyPrefix: "gw-aaaaaa", TeamID: strp("team_1"), ConfigID: strp("cfg_1"), UserID: strp("usr_1"), Metadata: json.RawMessage(`{"a":"b"}`)},
			{ID: "key_off", OrgID: "org_1", Name: "off", KeyHash: "hashoff", KeyPrefix: "gw-bbbbbb", Disabled: true},
			{ID: "key_old", OrgID: "org_1", Name: "old", KeyHash: "hashold", KeyPrefix: "gw-cccccc", ExpiresAt: buildNow.Add(-time.Hour)},
		},
		providers: []store.Provider{
			{ID: "prov_openai", OrgID: "org_1", Slug: "openai", Type: "openai", Name: "OpenAI", BaseURL: "https://api.example.test", Enabled: true},
			{ID: "prov_hf", OrgID: "org_1", Slug: "huggingface", Type: "huggingface", Name: "HF", Enabled: true},
			{ID: "prov_off", OrgID: "org_1", Slug: "off", Type: "openai", Name: "Off", Enabled: false},
			{ID: "prov_other", OrgID: "org_2", Slug: "openai", Type: "openai", Name: "Other OpenAI", Enabled: true},
		},
		models: []store.Model{
			{ID: "mdl_gpt5", ProviderID: "prov_openai", Name: "gpt-5", UpstreamID: "gpt-5-up", Enabled: true},
			{ID: "mdl_llama", ProviderID: "prov_hf", Name: "meta-llama/Llama-3.1-8B", UpstreamID: "up", Enabled: true},
			{ID: "mdl_off", ProviderID: "prov_openai", Name: "gpt-off", Enabled: false},
			{ID: "mdl_ofdis", ProviderID: "prov_off", Name: "gpt-x", Enabled: true},
			{ID: "mdl_other", ProviderID: "prov_other", Name: "gpt-5", UpstreamID: "other-up", Enabled: true},
		},
		aliases: []store.Alias{{ID: "als_1", OrgID: "org_1", Name: "fast", ConfigID: "cfg_1"}},
	}
}

func testCipher(t *testing.T) *secrets.Cipher {
	t.Helper()
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i + 1)
	}
	mk, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(b))
	if err != nil {
		t.Fatal(err)
	}
	c, err := secrets.NewCipher(mk)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mustBuild(t *testing.T, src Reader, dec Decrypter) *Snapshot {
	t.Helper()
	s, err := Build(t.Context(), src, dec, 1, buildNow)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return s
}

func TestSplitSlug(t *testing.T) {
	tests := []struct {
		name         string
		slug         string
		wantProvider string
		wantModel    string
		wantOK       bool
	}{
		{"simple slug", "openai/gpt-5", "openai", "gpt-5", true},
		{"splits on the first slash only", "huggingface/meta-llama/Llama-3.1-8B", "huggingface", "meta-llama/Llama-3.1-8B", true},
		{"rejects a slug with no slash", "gpt-5", "", "", false},
		{"rejects an empty provider", "/gpt-5", "", "", false},
		{"rejects an empty model", "openai/", "", "", false},
		{"rejects the empty string", "", "", "", false},
		{"rejects a lone slash", "/", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, m, ok := SplitSlug(tt.slug)
			if p != tt.wantProvider || m != tt.wantModel || ok != tt.wantOK {
				t.Errorf("SplitSlug(%q) = (%q, %q, %v), want (%q, %q, %v)", tt.slug, p, m, ok, tt.wantProvider, tt.wantModel, tt.wantOK)
			}
		})
	}
}

func TestBuildIndexesKeysByHash(t *testing.T) {
	s := mustBuild(t, newFakeSource(baseData()), nil)

	k, ok := s.Key("hash1")
	if !ok {
		t.Fatal("Key(hash1) not found")
	}
	if k.ID != "key_1" || k.OrgID != "org_1" || k.Prefix != "gw-aaaaaa" || k.TeamID != "team_1" || k.ConfigID != "cfg_1" || k.UserID != "usr_1" {
		t.Errorf("key fields wrong: %+v", k)
	}
	if string(k.Metadata) != `{"a":"b"}` {
		t.Errorf("metadata = %s", k.Metadata)
	}

	for _, h := range []string{"unknown", "gw-aaaaaa", "hash", "HASH1", ""} {
		if _, ok := s.Key(h); ok {
			t.Errorf("Key(%q) found, want not found", h)
		}
	}

	off, ok := s.Key("hashoff")
	if !ok || !off.Disabled {
		t.Errorf("disabled key: ok=%v key=%+v, want present and Disabled", ok, off)
	}
	old, ok := s.Key("hashold")
	if !ok || !old.ExpiresAt.Equal(buildNow.Add(-time.Hour)) {
		t.Errorf("expired key: ok=%v key=%+v, want present with its ExpiresAt", ok, old)
	}
	if got := s.Stats().Keys; got != 3 {
		t.Errorf("Stats.Keys = %d, want 3", got)
	}
}

func TestBuildResolvesModelSlugOnFirstSlash(t *testing.T) {
	s := mustBuild(t, newFakeSource(baseData()), nil)

	tests := []struct {
		name         string
		org, slug    string
		wantModelID  string
		wantProvider string
		wantOK       bool
	}{
		{"simple model", "org_1", "openai/gpt-5", "mdl_gpt5", "prov_openai", true},
		{"model name containing a slash", "org_1", "huggingface/meta-llama/Llama-3.1-8B", "mdl_llama", "prov_hf", true},
		{"same provider slug resolves per org", "org_2", "openai/gpt-5", "mdl_other", "prov_other", true},
		{"unknown provider", "org_1", "nope/gpt-5", "", "", false},
		{"unknown model", "org_1", "openai/nope", "", "", false},
		{"slug with the model part split wrongly would miss", "org_1", "huggingface/meta-llama", "", "", false},
		{"no slash", "org_1", "gpt-5", "", "", false},
		{"unknown org", "org_9", "openai/gpt-5", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, p, ok := s.Model(tt.org, tt.slug)
			if ok != tt.wantOK {
				t.Fatalf("Model(%q, %q) ok = %v, want %v", tt.org, tt.slug, ok, tt.wantOK)
			}
			if !ok {
				if m != nil || p != nil {
					t.Errorf("not found must return nil model and provider, got %v %v", m, p)
				}
				return
			}
			if m.ID != tt.wantModelID || p.ID != tt.wantProvider {
				t.Errorf("Model(%q, %q) = model %s provider %s, want %s %s", tt.org, tt.slug, m.ID, p.ID, tt.wantModelID, tt.wantProvider)
			}
		})
	}
	if m, _, _ := s.Model("org_1", "openai/gpt-5"); m.UpstreamID != "gpt-5-up" {
		t.Errorf("UpstreamID = %q", m.UpstreamID)
	}
	if p, ok := s.Provider("org_1", "openai"); !ok || p.BaseURL != "https://api.example.test" {
		t.Errorf("Provider lookup: ok=%v p=%+v", ok, p)
	}
	if p, ok := s.ProviderByID("prov_hf"); !ok || p.Slug != "huggingface" {
		t.Errorf("ProviderByID lookup: ok=%v p=%+v", ok, p)
	}
}

func TestBuildExcludesDisabledEntities(t *testing.T) {
	data := baseData()
	data.creds = []store.ProviderCredential{
		{ID: "cred_on", ProviderID: "prov_openai", Label: "on", Ciphertext: "ct-on", Weight: 1, Enabled: true},
		{ID: "cred_off", ProviderID: "prov_openai", Label: "off", Ciphertext: "ct-off", Weight: 1, Enabled: false},
		{ID: "cred_ofdis", ProviderID: "prov_off", Label: "of-disabled-provider", Ciphertext: "ct-ofdis", Weight: 1, Enabled: true},
	}
	dec := &fakeDecrypter{}
	s := mustBuild(t, newFakeSource(data), dec)

	if _, ok := s.Provider("org_1", "off"); ok {
		t.Error("disabled provider is visible")
	}
	if _, ok := s.ProviderByID("prov_off"); ok {
		t.Error("disabled provider is visible by ID")
	}
	if _, _, ok := s.Model("org_1", "openai/gpt-off"); ok {
		t.Error("disabled model is visible")
	}
	if _, _, ok := s.Model("org_1", "off/gpt-x"); ok {
		t.Error("model of a disabled provider is visible")
	}
	p, _ := s.Provider("org_1", "openai")
	if len(p.Credentials) != 1 || p.Credentials[0].ID != "cred_on" {
		t.Errorf("credentials = %+v, want only cred_on", p.Credentials)
	}
	if !reflect.DeepEqual(dec.opened, []string{"ct-on"}) {
		t.Errorf("decrypter opened %v, want only the enabled credential of an enabled provider", dec.opened)
	}
	st := s.Stats()
	if st.Providers != 3 || st.Models != 3 || st.Credentials != 1 {
		t.Errorf("stats = %+v, want 3 providers, 3 models, 1 credential", st)
	}
}

func TestBuildDecryptsCredentials(t *testing.T) {
	const plain = "sk-test-PLAINTEXT-0001"
	c := testCipher(t)
	ct, err := c.Encrypt(secrets.NewSecret(plain), secrets.CredentialAAD("cred_1"))
	if err != nil {
		t.Fatal(err)
	}
	data := baseData()
	data.creds = []store.ProviderCredential{{ID: "cred_1", ProviderID: "prov_openai", Label: "primary", Ciphertext: ct, KeyVersion: 1, Weight: 7, Enabled: true}}
	s := mustBuild(t, newFakeSource(data), c)

	p, _ := s.Provider("org_1", "openai")
	if len(p.Credentials) != 1 {
		t.Fatalf("credentials = %d, want 1", len(p.Credentials))
	}
	cred := p.Credentials[0]
	if cred.Secret.Reveal() != plain || cred.Weight != 7 || cred.Label != "primary" {
		t.Errorf("credential not decrypted correctly: label=%q weight=%d", cred.Label, cred.Weight)
	}

	// No formatter, structured log or JSON encoding may leak plaintext or ciphertext.
	var out []string
	out = append(out, fmt.Sprintf("%v %+v %#v", p, p, p), fmt.Sprintf("%v %+v %#v", cred, cred, cred))
	for name, h := range map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	} {
		var b bytes.Buffer
		slog.New(h(&b)).Info("provider", "provider", p, "credential", cred, "secret", cred.Secret)
		out = append(out, name+": "+b.String())
	}
	js, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, string(js))
	for _, s := range out {
		if strings.Contains(s, plain) || strings.Contains(s, ct) {
			t.Errorf("output leaks a secret: %s", s)
		}
	}
}

func TestBuildFailsWithoutDecrypterWhenCredentialsExist(t *testing.T) {
	data := baseData()
	data.creds = []store.ProviderCredential{
		{ID: "cred_1", ProviderID: "prov_openai", Ciphertext: "CIPHERTEXT-SENTINEL-1", Enabled: true},
		{ID: "cred_2", ProviderID: "prov_hf", Ciphertext: "CIPHERTEXT-SENTINEL-2", Enabled: true},
	}
	s, err := Build(t.Context(), newFakeSource(data), nil, 1, buildNow)
	if s != nil {
		t.Error("Build returned a snapshot with an error")
	}
	if !errors.Is(err, secrets.ErrMasterKeyMissing) {
		t.Fatalf("err = %v, want ErrMasterKeyMissing", err)
	}
	if !strings.Contains(err.Error(), "2 enabled provider credentials") {
		t.Errorf("message does not state the count: %v", err)
	}
	if strings.Contains(err.Error(), "CIPHERTEXT-SENTINEL") {
		t.Errorf("message leaks ciphertext: %v", err)
	}
}

func TestBuildWithoutDecrypterOKWhenNoEnabledCredentials(t *testing.T) {
	data := baseData()
	// Disabled credentials, and credentials of a disabled provider, do not need a key.
	data.creds = []store.ProviderCredential{
		{ID: "cred_off", ProviderID: "prov_openai", Ciphertext: "x", Enabled: false},
		{ID: "cred_ofdis", ProviderID: "prov_off", Ciphertext: "x", Enabled: true},
	}
	s := mustBuild(t, newFakeSource(data), nil)
	p, _ := s.Provider("org_1", "openai")
	if len(p.Credentials) != 0 {
		t.Errorf("credentials = %d, want 0", len(p.Credentials))
	}
}

func TestBuildDropsUndecryptableCredential(t *testing.T) {
	c := testCipher(t)
	good, err := c.Encrypt(secrets.NewSecret("sk-good"), secrets.CredentialAAD("cred_good"))
	if err != nil {
		t.Fatal(err)
	}
	// Encrypted under another credential's AAD: opens with the right key but fails to authenticate.
	wrongAAD, err := c.Encrypt(secrets.NewSecret("sk-moved"), secrets.CredentialAAD("cred_elsewhere"))
	if err != nil {
		t.Fatal(err)
	}
	data := baseData()
	data.creds = []store.ProviderCredential{
		{ID: "cred_wrong", ProviderID: "prov_openai", Ciphertext: wrongAAD, Enabled: true},
		{ID: "cred_corrupt", ProviderID: "prov_openai", Ciphertext: "v1:CORRUPT-SENTINEL", Enabled: true},
		{ID: "cred_future", ProviderID: "prov_openai", Ciphertext: "v9:CIPHERTEXT-SENTINEL", Enabled: true},
		{ID: "cred_good", ProviderID: "prov_openai", Ciphertext: good, Enabled: true},
	}
	s := mustBuild(t, newFakeSource(data), c)

	p, _ := s.Provider("org_1", "openai")
	if len(p.Credentials) != 1 || p.Credentials[0].ID != "cred_good" || p.Credentials[0].Secret.Reveal() != "sk-good" {
		t.Fatalf("credentials = %+v, want only cred_good", p.Credentials)
	}
	issues := s.Issues()
	if len(issues) != 3 {
		t.Fatalf("issues = %+v, want 3", issues)
	}
	wantIDs := []string{"cred_wrong", "cred_corrupt", "cred_future"}
	for i, is := range issues {
		if is.Kind != IssueCredentialUndecryptable || is.ID != wantIDs[i] {
			t.Errorf("issue %d = %+v, want credential_undecryptable for %s", i, is, wantIDs[i])
		}
		for _, secret := range []string{wrongAAD, "CORRUPT-SENTINEL", "CIPHERTEXT-SENTINEL", "sk-moved"} {
			if strings.Contains(is.Detail, secret) {
				t.Errorf("issue detail leaks %q: %q", secret, is.Detail)
			}
		}
	}
	if !strings.Contains(issues[2].Detail, "key version") {
		t.Errorf("unknown key version should be categorised, got %q", issues[2].Detail)
	}
}

func TestBuildDropsOrphanPolicyAndBudget(t *testing.T) {
	data := baseData()
	data.policies = []store.Policy{
		{ID: "pol_org", ScopeType: store.ScopeOrg, ScopeID: "org_1", Body: json.RawMessage(`{"o":1}`)},
		{ID: "pol_team", ScopeType: store.ScopeTeam, ScopeID: "team_1", Body: json.RawMessage(`{"t":1}`)},
		{ID: "pol_key", ScopeType: store.ScopeKey, ScopeID: "key_1", Body: json.RawMessage(`{"k":1}`)},
		{ID: "pol_orphan", ScopeType: store.ScopeTeam, ScopeID: "team_gone", Body: json.RawMessage(`{}`)},
	}
	data.budgets = []store.Budget{
		{ID: "bud_team", ScopeType: store.ScopeTeam, ScopeID: "team_1", Period: store.PeriodMonthly, LimitNanoUSD: 100, SpentNanoUSD: 7},
		{ID: "bud_key", ScopeType: store.ScopeKey, ScopeID: "key_1", Period: store.PeriodDaily, LimitNanoUSD: 5},
		{ID: "bud_orphan", ScopeType: store.ScopeTeam, ScopeID: "team_gone", Period: store.PeriodTotal, LimitNanoUSD: 1},
	}
	s := mustBuild(t, newFakeSource(data), nil)

	for _, tt := range []struct {
		scope store.ScopeType
		id    string
		body  string
	}{
		{store.ScopeOrg, "org_1", `{"o":1}`},
		{store.ScopeTeam, "team_1", `{"t":1}`},
		{store.ScopeKey, "key_1", `{"k":1}`},
	} {
		p, ok := s.Policy(tt.scope, tt.id)
		if !ok || string(p.Body) != tt.body {
			t.Errorf("Policy(%s, %s) = %+v ok=%v, want body %s", tt.scope, tt.id, p, ok, tt.body)
		}
	}
	if _, ok := s.Policy(store.ScopeTeam, "team_gone"); ok {
		t.Error("orphan policy kept")
	}
	if b := s.Budgets(store.ScopeTeam, "team_1"); len(b) != 1 || b[0].LimitNanoUSD != 100 || b[0].SpentNanoUSD != 7 || b[0].Period != store.PeriodMonthly {
		t.Errorf("team budgets = %+v", b)
	}
	if b := s.Budgets(store.ScopeKey, "key_1"); len(b) != 1 {
		t.Errorf("key budgets = %+v", b)
	}
	if b := s.Budgets(store.ScopeTeam, "team_gone"); len(b) != 0 {
		t.Errorf("orphan budget kept: %+v", b)
	}

	got := map[IssueKind]string{}
	for _, is := range s.Issues() {
		got[is.Kind] = is.ID
	}
	if got[IssueOrphanPolicy] != "pol_orphan" || got[IssueOrphanBudget] != "bud_orphan" || len(s.Issues()) != 2 {
		t.Errorf("issues = %+v, want one orphan policy and one orphan budget", s.Issues())
	}
	if st := s.Stats(); st.Policies != 3 || st.Budgets != 2 {
		t.Errorf("stats = %+v, want 3 policies and 2 budgets", st)
	}
}

func TestBuildDanglingConfigReferences(t *testing.T) {
	data := baseData()
	data.keys = append(data.keys, store.VirtualKey{ID: "key_dangling", OrgID: "org_1", Name: "d", KeyHash: "hashdangling", KeyPrefix: "gw-dddddd", ConfigID: strp("cfg_gone")})
	data.aliases = append(data.aliases, store.Alias{ID: "als_dangling", OrgID: "org_1", Name: "broken", ConfigID: "cfg_gone"})
	s := mustBuild(t, newFakeSource(data), nil)

	k, ok := s.Key("hashdangling")
	if !ok || k.ConfigID != "cfg_gone" {
		t.Fatalf("dangling key: ok=%v key=%+v, want kept with its ConfigID", ok, k)
	}
	if _, ok := s.Config("cfg_gone"); ok {
		t.Error("Config(cfg_gone) found")
	}
	if _, ok := s.Alias("org_1", "broken"); ok {
		t.Error("alias with a missing config was kept")
	}
	if a, ok := s.Alias("org_1", "fast"); !ok || a.ConfigID != "cfg_1" {
		t.Errorf("healthy alias: ok=%v alias=%+v", ok, a)
	}
	if c, ok := s.Config("cfg_1"); !ok || c.Version != 3 || string(c.Body) != `{"strategy":"single"}` {
		t.Errorf("config = %+v ok=%v", c, ok)
	}
	kinds := map[IssueKind]string{}
	for _, is := range s.Issues() {
		kinds[is.Kind] = is.ID
	}
	if kinds[IssueDanglingKeyConfig] != "key_dangling" || kinds[IssueDanglingAliasConfig] != "als_dangling" || len(s.Issues()) != 2 {
		t.Errorf("issues = %+v", s.Issues())
	}
}

func TestBuildDoesNotRetainUsers(t *testing.T) {
	// Compile-level: Reader has no user method, so Build cannot read users.
	rt := reflect.TypeFor[Reader]()
	for i := range rt.NumMethod() {
		if strings.Contains(rt.Method(i).Name, "User") {
			t.Errorf("Reader has user method %s", rt.Method(i).Name)
		}
	}
	// Runtime: no snapshot entity has a field that could hold a password or a key hash.
	for _, typ := range []reflect.Type{
		reflect.TypeFor[Key](), reflect.TypeFor[Org](), reflect.TypeFor[Team](), reflect.TypeFor[Provider](),
		reflect.TypeFor[Credential](), reflect.TypeFor[Model](), reflect.TypeFor[Alias](), reflect.TypeFor[Config](),
		reflect.TypeFor[Policy](), reflect.TypeFor[Budget](), reflect.TypeFor[Snapshot](),
	} {
		for i := range typ.NumField() {
			name := strings.ToLower(typ.Field(i).Name)
			if strings.Contains(name, "password") || strings.Contains(name, "hash") || strings.Contains(name, "user") && typ != reflect.TypeFor[Key]() {
				t.Errorf("%s.%s must not exist", typ.Name(), typ.Field(i).Name)
			}
		}
	}
}

func TestBuildReadErrors(t *testing.T) {
	want := map[string]string{
		"ListOrgs": "list orgs", "ListServiceAccounts": "list service accounts", "ListTeams": "list teams", "ListVirtualKeys": "list virtual keys",
		"ListProviders": "list providers", "ListAllCredentials": "list credentials", "ListAllModels": "list models",
		"ListAliases": "list aliases", "ListConfigs": "list configs", "ListPolicies": "list policies", "ListBudgets": "list budgets",
		"ListSharedBudgets": "list shared budgets", "ListSharedBudgetAttachments": "list shared budget attachments",
	}
	if len(want) != len(readerMethods) {
		t.Fatalf("table covers %d methods, Reader has %d", len(want), len(readerMethods))
	}
	for _, method := range readerMethods {
		t.Run(method, func(t *testing.T) {
			src := newFakeSource(baseData())
			src.setErr(method, errBoom)
			s, err := Build(t.Context(), src, nil, 1, buildNow)
			if s != nil {
				t.Error("Build returned a snapshot with an error")
			}
			if !errors.Is(err, errBoom) {
				t.Fatalf("err = %v, want it to wrap the cause", err)
			}
			if !strings.Contains(err.Error(), want[method]) || !strings.HasPrefix(err.Error(), "snapshot: build:") {
				t.Errorf("err = %q, want it to name %q", err, want[method])
			}
		})
	}
}

func TestBuildHonoursContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	src := newFakeSource(baseData())
	s, err := Build(ctx, src, nil, 1, buildNow)
	if s != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Build = (%v, %v), want (nil, context.Canceled)", s, err)
	}
	if n := src.callCount("ListOrgs"); n != 0 {
		t.Errorf("ListOrgs called %d times on a cancelled context", n)
	}

	// Cancelled between reads: the build stops at the next read.
	ctx2, cancel2 := context.WithCancel(t.Context())
	src2 := newFakeSource(baseData())
	src2.setHook(func(_ context.Context, method string) {
		if method == "ListPolicies" {
			cancel2()
		}
	})
	if _, err := Build(ctx2, src2, nil, 1, buildNow); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if n := src2.callCount("ListBudgets"); n != 0 {
		t.Errorf("ListBudgets called after cancellation")
	}
}

func TestBuildListOrderIsStable(t *testing.T) {
	data := baseData()
	data.creds = []store.ProviderCredential{
		{ID: "cred_b", ProviderID: "prov_openai", Ciphertext: "b", Enabled: true},
		{ID: "cred_a", ProviderID: "prov_openai", Ciphertext: "a", Enabled: true},
		{ID: "cred_c", ProviderID: "prov_openai", Ciphertext: "c", Enabled: true},
	}
	data.budgets = []store.Budget{
		{ID: "b1", ScopeType: store.ScopeOrg, ScopeID: "org_1", Period: store.PeriodTotal},
		{ID: "b2", ScopeType: store.ScopeOrg, ScopeID: "org_1", Period: store.PeriodDaily},
		{ID: "b3", ScopeType: store.ScopeOrg, ScopeID: "org_1", Period: store.PeriodMonthly},
	}
	for range 3 {
		s := mustBuild(t, newFakeSource(data), &fakeDecrypter{})
		p, _ := s.Provider("org_1", "openai")
		var ids []string
		for _, c := range p.Credentials {
			ids = append(ids, c.ID)
		}
		if !reflect.DeepEqual(ids, []string{"cred_b", "cred_a", "cred_c"}) {
			t.Errorf("credential order = %v", ids)
		}
		var periods []store.Period
		for _, b := range s.Budgets(store.ScopeOrg, "org_1") {
			periods = append(periods, b.Period)
		}
		if !reflect.DeepEqual(periods, []store.Period{store.PeriodTotal, store.PeriodDaily, store.PeriodMonthly}) {
			t.Errorf("budget order = %v", periods)
		}
	}
}

func TestSnapshotUnaffectedByLaterStoreWrites(t *testing.T) {
	src := newFakeSource(baseData())
	s1 := mustBuild(t, src, nil)

	src.update(func(d *fakeData) {
		d.keys = append(d.keys, store.VirtualKey{ID: "key_new", OrgID: "org_1", Name: "new", KeyHash: "hashnew", KeyPrefix: "gw-eeeeee"})
		d.keys[0].Disabled = true
		d.providers[0].Name = "Renamed"
		d.orgs = nil
	})

	if _, ok := s1.Key("hashnew"); ok {
		t.Error("held snapshot sees a later key")
	}
	if k, _ := s1.Key("hash1"); k.Disabled {
		t.Error("held snapshot sees a later update")
	}
	if p, _ := s1.Provider("org_1", "openai"); p.Name != "OpenAI" {
		t.Errorf("held snapshot sees a rename: %q", p.Name)
	}
	if _, ok := s1.Org("org_1"); !ok {
		t.Error("held snapshot lost an org")
	}

	s2, err := Build(t.Context(), src, nil, 2, buildNow)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Version() != 2 {
		t.Errorf("version = %d, want 2", s2.Version())
	}
	// The new build reflects the emptied org list: with no orgs, nothing is read per org.
	if _, ok := s2.Org("org_1"); ok {
		t.Error("new build still has org_1")
	}
	if _, ok := s2.Key("hash1"); ok {
		t.Error("new build still has a key of a vanished org")
	}
}

// lateKeySource commits a key with its limits just before the keys are read,
// after the policies and budgets were.
type lateKeySource struct{ *fakeSource }

func (s lateKeySource) ListVirtualKeys(ctx context.Context, orgID string) ([]store.VirtualKey, error) {
	s.mu.Lock()
	if !slices.ContainsFunc(s.data.keys, func(k store.VirtualKey) bool { return k.ID == "key_late" }) {
		s.data.keys = append(s.data.keys, store.VirtualKey{ID: "key_late", OrgID: orgID, KeyHash: "late"})
		s.data.policies = append(s.data.policies, store.Policy{ID: "pol_late", ScopeType: store.ScopeKey, ScopeID: "key_late"})
		s.data.budgets = append(s.data.budgets, store.Budget{ID: "bud_late", ScopeType: store.ScopeKey, ScopeID: "key_late", Period: store.PeriodDaily})
	}
	s.mu.Unlock()
	return s.fakeSource.ListVirtualKeys(ctx, orgID)
}

func TestBuildKeyCreatedMidBuildHasItsLimits(t *testing.T) {
	src := lateKeySource{newFakeSource(baseData())}
	s, err := Build(t.Context(), src, &fakeDecrypter{}, 1, buildNow)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Policy(store.ScopeKey, "key_late"); !ok {
		t.Error("the late key has no policy")
	}
	if got := len(s.Budgets(store.ScopeKey, "key_late")); got != 1 {
		t.Errorf("late key budgets = %d, want 1", got)
	}
}

// A key committed with its shared budget while a build runs must never be seen
// without it: that would serve it unbudgeted until the next build.
func TestBuildKeyCreatedMidBuildHasItsSharedBudget(t *testing.T) {
	// The commit lands just before each read in turn.
	for _, method := range []string{"ListPolicies", "ListBudgets", "ListSharedBudgetAttachments", "ListVirtualKeys", "ListSharedBudgets", "ListProviders"} {
		t.Run(method, func(t *testing.T) {
			src := newFakeSource(baseData())
			var once sync.Once
			src.setHook(func(_ context.Context, m string) {
				if m != method {
					return
				}
				once.Do(func() {
					src.update(func(d *fakeData) {
						d.keys = append(d.keys, store.VirtualKey{ID: "key_late", OrgID: "org_1", KeyHash: "late"})
						d.shared = append(d.shared, store.SharedBudget{ID: "sbud_late", OrgID: "org_1"})
						d.attached = append(d.attached, store.SharedBudgetAttachment{KeyID: "key_late", BudgetID: "sbud_late"})
						d.budgets = append(d.budgets, store.Budget{ID: "bud_late", ScopeType: store.ScopeShared, ScopeID: "sbud_late", Period: store.PeriodDaily})
					})
				})
			})
			s := mustBuild(t, src, nil)
			if _, ok := s.Key("late"); !ok {
				return // not served at all
			}
			if got := len(s.SharedBudgets("key_late")); got != 1 {
				t.Errorf("shared budgets = %d, want 1", got)
			}
			if got := len(s.Budgets(store.ScopeShared, "sbud_late")); got != 1 {
				t.Errorf("shared budget periods = %d, want 1", got)
			}
		})
	}
}

// A key deleted mid-build loses its attachments with it; if the build still
// holds the key it keeps the budget.
func TestBuildKeyDeletedMidBuildKeepsItsSharedBudget(t *testing.T) {
	d := baseData()
	d.shared = []store.SharedBudget{{ID: "sbud_1", OrgID: "org_1"}}
	d.attached = []store.SharedBudgetAttachment{{KeyID: "key_1", BudgetID: "sbud_1"}}
	src := newFakeSource(d)
	src.setHook(func(_ context.Context, m string) {
		if m == "ListSharedBudgets" {
			src.update(func(d *fakeData) { d.attached = nil })
		}
	})
	if got := len(mustBuild(t, src, nil).SharedBudgets("key_1")); got != 1 {
		t.Errorf("shared budgets = %d, want 1", got)
	}
}
