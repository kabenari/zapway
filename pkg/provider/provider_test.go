package provider_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/provider"
)

func TestCredentialDoesNotLeakSecret(t *testing.T) {
	const secret = "zw-test-secret-value"
	c := provider.Credential{ID: "c1", Label: "main", Secret: secrets.NewSecret(secret), Weight: 1}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("cred", "cred", c)
	for name, out := range map[string]string{
		"%v":   fmt.Sprintf("%v", c),
		"%+v":  fmt.Sprintf("%+v", c),
		"%#v":  fmt.Sprintf("%#v", c),
		"slog": buf.String(),
	} {
		if strings.Contains(out, secret) {
			t.Errorf("%s leaks the secret: %q", name, out)
		}
	}
}

func TestAliasesAreCanonicalTypes(t *testing.T) {
	pairs := []struct {
		name        string
		alias, orig reflect.Type
	}{
		{"ChatRequest", reflect.TypeFor[provider.ChatRequest](), reflect.TypeFor[canonical.ChatRequest]()},
		{"ChatResponse", reflect.TypeFor[provider.ChatResponse](), reflect.TypeFor[canonical.ChatResponse]()},
		{"Stream", reflect.TypeFor[provider.Stream](), reflect.TypeFor[canonical.Stream]()},
		{"Usage", reflect.TypeFor[provider.Usage](), reflect.TypeFor[canonical.Usage]()},
	}
	for _, p := range pairs {
		if p.alias != p.orig {
			t.Errorf("provider.%s is not an alias of the canonical type", p.name)
		}
	}
}

// nativeProbe pins the shapes of the optional native interfaces at compile time.
type nativeProbe struct{}

func (nativeProbe) Messages(context.Context, *provider.NativeRequest) (*provider.NativeResponse, error) {
	return nil, provider.ErrNotSupported
}

func (nativeProbe) MessagesStream(context.Context, *provider.NativeRequest) (provider.NativeStream, error) {
	return nil, provider.ErrNotSupported
}

func (nativeProbe) Responses(context.Context, *provider.NativeRequest) (*provider.NativeResponse, error) {
	return nil, provider.ErrNotSupported
}

func (nativeProbe) ResponsesStream(context.Context, *provider.NativeRequest) (provider.NativeStream, error) {
	return nil, provider.ErrNotSupported
}

type nativeStreamProbe struct{ io.ReadCloser }

func (nativeStreamProbe) Usage() *canonical.Usage { return nil }

var (
	_ provider.MessagesNative  = nativeProbe{}
	_ provider.ResponsesNative = nativeProbe{}
	_ provider.NativeStream    = nativeStreamProbe{}
	_ provider.Provider        = (*stub)(nil)
)

func TestNativeInterfacesDetectedByTypeAssertion(t *testing.T) {
	var p any = &stub{}
	if _, ok := p.(provider.MessagesNative); ok {
		t.Fatal("stub must not satisfy MessagesNative")
	}
	var n any = nativeProbe{}
	if _, ok := n.(provider.MessagesNative); !ok {
		t.Fatal("probe must satisfy MessagesNative")
	}
	if _, ok := n.(provider.ResponsesNative); !ok {
		t.Fatal("probe must satisfy ResponsesNative")
	}
	_ = http.Header{}
}
