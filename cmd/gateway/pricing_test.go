package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/pricing"
)

// Synthetic prices only; the shipped catalogue is never read for values here.
const testCatalogueV1 = `version: 1
currency: USD
updated: 2026-12-01
models:
  - provider: openai-compatible
    id: llama3.2
    input_per_mtok: 1.0
    output_per_mtok: 2.0
`

func capturedLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseConfigPricingOverride(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{name: "default is empty"},
		{name: "env", env: map[string]string{"GW_PRICING_OVERRIDE": "/etc/p.yaml"}, want: "/etc/p.yaml"},
		{name: "flag", args: []string{"-pricing-override", "/tmp/p.yaml"}, want: "/tmp/p.yaml"},
		{name: "flag beats env", args: []string{"-pricing-override", "/tmp/p.yaml"}, env: map[string]string{"GW_PRICING_OVERRIDE": "/etc/p.yaml"}, want: "/tmp/p.yaml"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := parseConfig(tt.args, envFrom(tt.env), &bytes.Buffer{})
			if err != nil {
				t.Fatal(err)
			}
			if got.PricingOverride != tt.want {
				t.Errorf("PricingOverride = %q, want %q", got.PricingOverride, tt.want)
			}
		})
	}
}

func TestPricingOverridePath(t *testing.T) {
	p, explicit := pricingOverridePath(config{DBPath: "/data/zapway.db"})
	if want := filepath.Join("/data", "pricing.override.yaml"); p != want || explicit {
		t.Errorf("default = %q, %v; want %q, false", p, explicit, want)
	}
	p, explicit = pricingOverridePath(config{DBPath: "/data/zapway.db", PricingOverride: "/etc/x.yaml"})
	if p != "/etc/x.yaml" || !explicit {
		t.Errorf("explicit = %q, %v; want /etc/x.yaml, true", p, explicit)
	}
}

func TestLoadPricingShippedCatalogueParses(t *testing.T) {
	log, _ := capturedLogger()
	if _, err := loadPricing(config{DBPath: filepath.Join(t.TempDir(), "gw.db")}, log); err != nil {
		t.Fatal(err)
	}
}

func TestLoadPricingDefaultMissingOK(t *testing.T) {
	log, buf := capturedLogger()
	cat, err := loadPricingFrom([]byte(testCatalogueV1), config{DBPath: filepath.Join(t.TempDir(), "gw.db")}, log)
	if err != nil {
		t.Fatal(err)
	}
	if got := cat.Info().OverrideModels; got != 0 {
		t.Errorf("override_models = %d, want 0", got)
	}
	if !strings.Contains(buf.String(), "pricing loaded") {
		t.Errorf("no 'pricing loaded' line in %s", buf)
	}
}

func TestLoadPricingExplicitMissingFails(t *testing.T) {
	log, _ := capturedLogger()
	missing := filepath.Join(t.TempDir(), "nope.yaml")
	_, err := loadPricingFrom([]byte(testCatalogueV1), config{PricingOverride: missing}, log)
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("err = %v, want an error naming %s", err, missing)
	}
}

func TestLoadPricingMalformedOverrideFails(t *testing.T) {
	dir := t.TempDir()
	const secretish = "SENTINEL-CONTENT-9f3a"
	// Line 3 is not valid YAML; the sentinel must not appear in the error.
	path := writeFile(t, dir, "pricing.override.yaml", "version: 1\ncurrency: USD\nmodels: [ "+secretish+"\n")
	log, _ := capturedLogger()
	_, err := loadPricingFrom([]byte(testCatalogueV1), config{DBPath: filepath.Join(dir, "gw.db")}, log)
	if err == nil {
		t.Fatal("malformed override loaded")
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "line") {
		t.Errorf("err = %v, want the path and a line number", err)
	}
	if strings.Contains(err.Error(), secretish) {
		t.Errorf("err leaks file content: %v", err)
	}
}

func TestLoadPricingOversizedOverrideFails(t *testing.T) {
	dir := t.TempDir()
	body := "version: 1\ncurrency: USD\n# " + strings.Repeat("x", maxPricingOverrideBytes) + "\nmodels: []\n"
	writeFile(t, dir, "pricing.override.yaml", body)
	log, _ := capturedLogger()
	_, err := loadPricingFrom([]byte(testCatalogueV1), config{DBPath: filepath.Join(dir, "gw.db")}, log)
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want a size error", err)
	}
}

func TestLoadPricingWarningsLogged(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "pricing.override.yaml", "version: 1\ncurrency: USD\nmodels:\n  - provider: openai-compatible\n    id: gone-model\n    output_per_mtok: 9\n")
	log, buf := capturedLogger()
	cat, err := loadPricingFrom([]byte(testCatalogueV1), config{DBPath: filepath.Join(dir, "gw.db")}, log)
	if err != nil {
		t.Fatalf("a partial override for an unknown model must not fail the load: %v", err)
	}
	if len(cat.Warnings()) != 1 {
		t.Fatalf("warnings = %v, want 1", cat.Warnings())
	}
	if out := buf.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "gone-model") {
		t.Errorf("no warn line for the partial override in %s", out)
	}
}

func TestLoadPricingOverrideAppliesPerField(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "pricing.override.yaml", "version: 1\ncurrency: USD\nmodels:\n  - provider: openai-compatible\n    id: llama3.2\n    output_per_mtok: 9\n")
	log, _ := capturedLogger()
	cat, err := loadPricingFrom([]byte(testCatalogueV1), config{DBPath: filepath.Join(dir, "gw.db")}, log)
	if err != nil {
		t.Fatal(err)
	}
	r, priced := cat.Resolve("openai-compatible", "llama3.2", pricing.Rates{})
	if !priced || r.Input != 1_000_000_000 || r.Output != 9_000_000_000 {
		t.Errorf("rates = %+v priced=%v, want input 1e9 (catalogue) and output 9e9 (override)", r, priced)
	}
}

func TestLoadPricingBadEmbeddedCatalogueFails(t *testing.T) {
	log, _ := capturedLogger()
	if _, err := loadPricingFrom([]byte("version: 9\n"), config{DBPath: filepath.Join(t.TempDir(), "gw.db")}, log); err == nil {
		t.Fatal("bad embedded catalogue loaded")
	}
}
