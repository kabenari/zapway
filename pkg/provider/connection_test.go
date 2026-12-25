package provider_test

import (
	"context"
	"testing"

	"github.com/zapway/zapway/pkg/provider"
)

type fakeTester struct{}

func (fakeTester) TestConnection(context.Context) (provider.ConnectionResult, error) {
	return provider.ConnectionResult{Identity: "id", Details: map[string]string{"region": "r"}}, nil
}

func TestConnectionTesterDetectedByAssertion(t *testing.T) {
	var v any = fakeTester{}
	ct, ok := v.(provider.ConnectionTester)
	if !ok {
		t.Fatal("fakeTester does not satisfy provider.ConnectionTester")
	}
	res, err := ct.TestConnection(t.Context())
	if err != nil || res.Identity != "id" || res.Details["region"] != "r" {
		t.Fatalf("got %+v, %v", res, err)
	}
	var zero provider.ConnectionResult
	if zero.Identity != "" || zero.Details != nil {
		t.Fatalf("zero value is not empty: %+v", zero)
	}
	var notTester any = struct{}{}
	if _, ok := notTester.(provider.ConnectionTester); ok {
		t.Fatal("empty struct must not satisfy ConnectionTester")
	}
}
