package provider_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// stub is a minimal Provider for registry tests.
type stub struct{ m provider.Manifest }

func (s *stub) Manifest() provider.Manifest                       { return s.m }
func (*stub) Init(provider.Config, provider.CredentialPool) error { return nil }
func (*stub) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return nil, provider.ErrNotSupported
}
func (*stub) Chat(context.Context, *canonical.ChatRequest) (*canonical.ChatResponse, error) {
	return nil, provider.ErrNotSupported
}
func (*stub) ChatStream(context.Context, *canonical.ChatRequest) (canonical.Stream, error) {
	return nil, provider.ErrNotSupported
}
func (*stub) MapError(resp *http.Response, _ []byte) *gwerr.Error {
	return gwerr.FromStatus(resp.StatusCode, resp.Header, "", "")
}

func stubFactory(id string) provider.Factory {
	m := validManifest()
	m.ID = id
	return func() provider.Provider { return &stub{m: m} }
}

func TestRegistryRegisterAndNew(t *testing.T) {
	t.Run("returns a fresh instance each call", func(t *testing.T) {
		r := provider.NewRegistry()
		if err := r.Register(stubFactory("a")); err != nil {
			t.Fatal(err)
		}
		p1, err1 := r.New("a")
		p2, err2 := r.New("a")
		if err1 != nil || err2 != nil || p1 == p2 {
			t.Fatalf("New returned %v %v (%v %v)", p1, p2, err1, err2)
		}
	})
	t.Run("unknown type is ErrUnknownProvider", func(t *testing.T) {
		if _, err := provider.NewRegistry().New("nope"); !errors.Is(err, provider.ErrUnknownProvider) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("duplicate id is an error", func(t *testing.T) {
		r := provider.NewRegistry()
		if err := r.Register(stubFactory("a")); err != nil {
			t.Fatal(err)
		}
		if err := r.Register(stubFactory("a")); err == nil {
			t.Fatal("duplicate must fail")
		}
	})
	t.Run("invalid manifest is an error", func(t *testing.T) {
		if err := provider.NewRegistry().Register(stubFactory("Bad ID")); err == nil {
			t.Fatal("invalid manifest must fail")
		}
	})
	t.Run("nil factory is an error", func(t *testing.T) {
		if err := provider.NewRegistry().Register(nil); err == nil {
			t.Fatal("nil factory must fail")
		}
	})
	t.Run("Manifests is sorted and copies", func(t *testing.T) {
		r := provider.NewRegistry()
		for _, id := range []string{"c", "a", "b"} {
			if err := r.Register(stubFactory(id)); err != nil {
				t.Fatal(err)
			}
		}
		ms := r.Manifests()
		if len(ms) != 3 || ms[0].ID != "a" || ms[1].ID != "b" || ms[2].ID != "c" {
			t.Fatalf("Manifests = %+v", ms)
		}
		ms[0].Capabilities[0] = "mutated"
		ms[0].AuthModes[0].Fields[0].Name = "mutated"
		got, ok := r.Manifest("a")
		if !ok || got.Capabilities[0] != provider.CapChat || got.AuthModes[0].Fields[0].Name != "api_key" {
			t.Fatalf("stored manifest was mutated: %+v", got)
		}
		if _, ok := r.Manifest("zzz"); ok {
			t.Fatal("unknown manifest found")
		}
	})
}

func TestRegistryConcurrentUse(t *testing.T) {
	r := provider.NewRegistry()
	if err := r.Register(stubFactory("a")); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%4 == 0 {
				_ = r.Register(stubFactory("x")) // exactly one succeeds; the rest are duplicates
			}
			if _, err := r.New("a"); err != nil {
				t.Error(err)
			}
			r.Manifest("a")
			r.Manifests()
		}()
	}
	wg.Wait()
}

func TestDefaultRegisterPanicsOnInvalid(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Register must panic on an invalid manifest")
		}
		if len(provider.Default().Manifests()) != 0 {
			t.Fatal("a failed Register must leave Default() empty")
		}
	}()
	provider.Register(stubFactory("Bad ID"))
}

func TestStaticPool(t *testing.T) {
	ctx := context.Background()
	t.Run("rotates in order", func(t *testing.T) {
		p := provider.StaticPool(provider.Credential{ID: "a"}, provider.Credential{ID: "b"})
		var got []string
		for range 4 {
			c, err := p.Pick(ctx)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, c.ID)
			p.Report(c.ID, errors.New("ignored"))
		}
		if want := "abab"; got[0]+got[1]+got[2]+got[3] != want {
			t.Fatalf("order = %v", got)
		}
	})
	t.Run("empty pool is ErrNoCredentials", func(t *testing.T) {
		if _, err := provider.StaticPool().Pick(ctx); !errors.Is(err, provider.ErrNoCredentials) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("cancelled context is returned", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := provider.StaticPool(provider.Credential{ID: "a"}).Pick(cctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
}
