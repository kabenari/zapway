package policy

import (
	"errors"
	"slices"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

func sb(scope store.ScopeType, b Body) ScopedBody {
	return ScopedBody{Scope: scope, ID: string(scope) + "-1", Body: b}
}

func TestMergeAllowMostSpecificWins(t *testing.T) {
	org := sb(store.ScopeOrg, Body{Allow: []string{"A"}})
	team := sb(store.ScopeTeam, Body{Allow: []string{"B"}})
	key := sb(store.ScopeKey, Body{Allow: []string{"C"}})
	unsetTeam := sb(store.ScopeTeam, Body{})
	unsetKey := sb(store.ScopeKey, Body{})

	tests := []struct {
		name       string
		bodies     []ScopedBody
		want       []string
		wantSource store.ScopeType
	}{
		{"org only", []ScopedBody{org, unsetTeam, unsetKey}, []string{"A"}, store.ScopeOrg},
		{"team overrides org", []ScopedBody{org, team, unsetKey}, []string{"B"}, store.ScopeTeam},
		{"key overrides team and org", []ScopedBody{org, team, key}, []string{"C"}, store.ScopeKey},
		{"key overrides org with no team", []ScopedBody{org, key}, []string{"C"}, store.ScopeKey},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := Merge(tc.bodies...)
			if !e.Restricted() {
				t.Fatal("want restricted")
			}
			if got := e.Allow(); !slices.Equal(got, tc.want) {
				t.Errorf("Allow() = %v, want %v", got, tc.want)
			}
			src, ok := e.AllowSource()
			if !ok || src != tc.wantSource {
				t.Errorf("AllowSource() = %v, %v; want %v, true", src, ok, tc.wantSource)
			}
		})
	}
}

func TestMergeEmptyAllowAllowsNothing(t *testing.T) {
	e := Merge(sb(store.ScopeOrg, Body{Allow: []string{"A"}}), sb(store.ScopeTeam, Body{Allow: []string{}}))
	if !e.Restricted() {
		t.Fatal("an empty allow list is a restriction")
	}
	if got := e.Allow(); got == nil || len(got) != 0 {
		t.Errorf("Allow() = %#v, want non-nil empty", got)
	}
	for _, name := range []string{"A", "openai/gpt-5", "*", ""} {
		if err := e.CheckRequested(name); !errors.Is(err, ErrModelNotAllowed) {
			t.Errorf("CheckRequested(%q) = %v, want ErrModelNotAllowed", name, err)
		}
	}
}

func TestMergeNoAllowAnywhereIsUnrestricted(t *testing.T) {
	e := Merge(sb(store.ScopeOrg, Body{Deny: []string{"x/y"}}), sb(store.ScopeKey, Body{}))
	if e.Restricted() {
		t.Error("Restricted() = true, want false")
	}
	if _, ok := e.AllowSource(); ok {
		t.Error("AllowSource ok = true, want false")
	}
	if e.Allow() != nil {
		t.Errorf("Allow() = %v, want nil", e.Allow())
	}
	if err := e.CheckRequested("anything/at-all"); err != nil {
		t.Errorf("CheckRequested = %v, want nil", err)
	}
}

func TestMergeOpenPolicy(t *testing.T) {
	e := Merge()
	if e.Restricted() || len(e.Deny()) != 0 || len(e.RequiredMetadata()) != 0 {
		t.Errorf("Merge() = %+v, want the open policy", e)
	}
	if err := e.CheckRequested("a/b"); err != nil {
		t.Errorf("CheckRequested = %v", err)
	}
	if err := e.CheckMetadata(nil); err != nil {
		t.Errorf("CheckMetadata = %v", err)
	}
}

func TestMergeDenyIsUnionAndCannotBeOverridden(t *testing.T) {
	e := Merge(
		sb(store.ScopeOrg, Body{Deny: []string{"X"}}),
		sb(store.ScopeKey, Body{Allow: []string{"X", "Y"}, Deny: []string{"Z"}}),
	)
	if got, want := e.Deny(), []string{"X", "Z"}; !slices.Equal(got, want) {
		t.Errorf("Deny() = %v, want %v", got, want)
	}
	if err := e.CheckRequested("X"); !errors.Is(err, ErrModelDenied) {
		t.Errorf("CheckRequested(X) = %v, want ErrModelDenied: a key allow cannot lift an org deny", err)
	}
	if err := e.CheckRequested("Y"); err != nil {
		t.Errorf("CheckRequested(Y) = %v, want nil", err)
	}
}

func TestMergeRequiredMetadataUnion(t *testing.T) {
	e := Merge(
		sb(store.ScopeOrg, Body{RequiredMetadata: []string{"feature", "env"}}),
		sb(store.ScopeTeam, Body{RequiredMetadata: []string{"env", "cost_center"}}),
		sb(store.ScopeKey, Body{RequiredMetadata: []string{"user_id"}}),
	)
	want := []string{"cost_center", "env", "feature", "user_id"}
	if got := e.RequiredMetadata(); !slices.Equal(got, want) {
		t.Errorf("RequiredMetadata() = %v, want %v", got, want)
	}
}

func TestMergeIsDeterministic(t *testing.T) {
	a := Merge(
		sb(store.ScopeOrg, Body{Deny: []string{"c", "a"}, RequiredMetadata: []string{"y", "x"}}),
		sb(store.ScopeKey, Body{Deny: []string{"b", "a"}, RequiredMetadata: []string{"x", "z"}}),
	)
	b := Merge(
		sb(store.ScopeOrg, Body{Deny: []string{"a", "b"}, RequiredMetadata: []string{"z", "x"}}),
		sb(store.ScopeKey, Body{Deny: []string{"a", "c"}, RequiredMetadata: []string{"y", "x"}}),
	)
	if !slices.Equal(a.Deny(), b.Deny()) {
		t.Errorf("Deny differs: %v vs %v", a.Deny(), b.Deny())
	}
	if !slices.Equal(a.RequiredMetadata(), b.RequiredMetadata()) {
		t.Errorf("RequiredMetadata differs: %v vs %v", a.RequiredMetadata(), b.RequiredMetadata())
	}
	if want := []string{"a", "b", "c"}; !slices.Equal(a.Deny(), want) {
		t.Errorf("Deny() = %v, want %v", a.Deny(), want)
	}
}

func TestMergeDoesNotAliasInputs(t *testing.T) {
	allow := []string{"a/*"}
	deny := []string{"a/x"}
	req := []string{"env"}
	e := Merge(sb(store.ScopeKey, Body{Allow: allow, Deny: deny, RequiredMetadata: req}))
	allow[0], deny[0], req[0] = "zzz", "zzz", "zzz"
	if got := e.Allow(); !slices.Equal(got, []string{"a/*"}) {
		t.Errorf("Allow() = %v after input mutation", got)
	}
	if got := e.Deny(); !slices.Equal(got, []string{"a/x"}) {
		t.Errorf("Deny() = %v after input mutation", got)
	}
	if got := e.RequiredMetadata(); !slices.Equal(got, []string{"env"}) {
		t.Errorf("RequiredMetadata() = %v after input mutation", got)
	}
}
