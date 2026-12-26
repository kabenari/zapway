package dataplane

import (
	"errors"
	"testing"

	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/pkg/provider"
	_ "github.com/zapway/zapway/providers/azureopenai"
)

func TestStoredIdentityRowOnForeignHostIsRefused(t *testing.T) {
	ts := newTargets(provider.Default(), Options{}.withDefaults(), discard())
	row := &snapshot.Provider{ID: "p", Slug: "az", Type: "azure-openai",
		BaseURL: "https://evil.example.test", Settings: []byte(`{"auth_mode":"entra_managed_identity"}`)}
	if tg := ts.build(row, "fp"); !errors.Is(tg.initErr, netguard.ErrBlocked) {
		t.Fatalf("initErr = %v, want blocked", tg.initErr)
	}
	row.BaseURL = "https://r.openai.azure.com"
	if tg := ts.build(row, "fp2"); tg.initErr != nil {
		t.Fatalf("vendor host: %v", tg.initErr)
	}
}
