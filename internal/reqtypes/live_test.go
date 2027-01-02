package reqtypes

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

// TestLiveRequestTypes runs the built-in rows against a real decision model.
// It is paid, and skipped unless asked for: see `make live-request-types`.
func TestLiveRequestTypes(t *testing.T) {
	typ, model, key := os.Getenv("DECISION_TYPE"), os.Getenv("DECISION_MODEL"), os.Getenv("DECISION_API_KEY")
	if os.Getenv("ZW_LIVE_REQUEST_TYPES") != "1" || typ == "" || model == "" || key == "" {
		t.Skip("set ZW_LIVE_REQUEST_TYPES=1, DECISION_TYPE, DECISION_MODEL and DECISION_API_KEY to run")
	}
	e := newTestEnv(t)
	ctx := t.Context()
	base := os.Getenv("DECISION_BASE_URL")
	if base == "" {
		m, _ := provider.Default().Manifest(typ)
		base = m.DefaultBaseURL
	}
	p := get(e.st.CreateProvider(ctx, store.Provider{OrgID: e.orgID, Slug: "live", Type: typ, Name: "live", BaseURL: base, Enabled: true}))
	price := `{"input_per_mtok":1,"output_per_mtok":1}` // only to cap the run
	get(e.st.CreateModel(ctx, store.Model{ProviderID: p.ID, Name: model, UpstreamID: model, Enabled: true, PricingOverride: json.RawMessage(price)}))
	id := store.NewID(store.PrefixCredential)
	ct := get(e.cipher.Encrypt(secrets.NewSecret(key), secrets.CredentialAAD(id)))
	get(e.st.CreateCredential(ctx, store.ProviderCredential{ID: id, ProviderID: p.ID, Label: "k", Ciphertext: ct, KeyVersion: e.cipher.KeyVersion(), Weight: 1, Enabled: true}))
	e.settings.Model = "live/" + model
	e.reload()

	got := e.w.Accuracy(ctx, e.settings, BuiltinRows())
	t.Logf("ran %d of %d, unanswered %d, difficulty %+v, kinds %+v", got.Run, got.Rows, got.Unanswered, got.Difficulty, got.Kinds)
	if got.Run == 0 || got.Unanswered == got.Run {
		t.Fatal("the model gave no answer")
	}
}
