package providertest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/pkg/provider/conformance"
	"github.com/zapway/zapway/pkg/provider/providertest"
)

// TestConformanceFake is the WI-6 "done when" test: a fake provider passes the harness.
func TestConformanceFake(t *testing.T) {
	conformance.Run(t, conformance.Suite{Factory: providertest.New, FixturesDir: "testdata"})
}

func TestConformanceFakeAuthModeNone(t *testing.T) {
	rep := conformance.Verify(context.Background(), conformance.Suite{
		Factory: providertest.New, FixturesDir: "testdata", AuthMode: "none",
	})
	if !rep.Verified {
		t.Fatalf("auth mode none is not verified: %v", rep.Failures())
	}
	res, ok := rep.Result("credential_used/chat_basic")
	if !ok || res.Skipped == "" {
		t.Fatalf("credential_used must be skipped for auth mode none, got %+v (found %v)", res, ok)
	}
}

func TestFakeRegistersInTestRegistry(t *testing.T) {
	r := provider.NewRegistry()
	if err := r.Register(providertest.New); err != nil {
		t.Fatal(err)
	}
	p, err := r.New("fake")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Init(provider.Config{BaseURL: "http://127.0.0.1:1"}, provider.StaticPool()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if len(provider.Default().Manifests()) != 0 {
		t.Fatal("the fake must not register in the process-wide registry")
	}
}

func TestFakeInitRejectsBadConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  provider.Config
	}{
		{"empty base url", provider.Config{}},
		{"non-http base url", provider.Config{BaseURL: "ftp://example.com"}},
		{"unknown auth mode", provider.Config{BaseURL: "http://127.0.0.1:1", AuthMode: "iam"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := providertest.New().Init(tc.cfg, provider.StaticPool())
			if !errors.Is(err, provider.ErrInvalidConfig) {
				t.Fatalf("Init = %v, want ErrInvalidConfig", err)
			}
		})
	}
}
