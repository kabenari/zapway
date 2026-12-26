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

func TestMergeAllowNeedsEveryLevel(t *testing.T) {
	org := sb(store.ScopeOrg, Body{Allow: []string{"a/*", "b/*"}})
	team := sb(store.ScopeTeam, Body{Allow: []string{"a/*", "c/*"}})
	key := sb(store.ScopeKey, Body{Allow: []string{"*"}})
	e := Merge(org, team, key)
	if err := e.CheckRequested("a/1"); err != nil {
		t.Errorf("CheckRequested(a/1) = %v, want nil", err)
	}
	for _, name := range []string{"b/1", "c/1", "d/1"} {
		if err := e.CheckRequested(name); !errors.Is(err, ErrModelNotAllowed) {
			t.Errorf("CheckRequested(%q) = %v, want ErrModelNotAllowed", name, err)
		}
	}
	if got := e.AllowLists(); len(got) != 3 || got[0].Scope != store.ScopeOrg || got[2].Scope != store.ScopeKey {
		t.Errorf("AllowLists = %v, want org, team, key", got)
	}
}

func TestMergeEmptyAllowAllowsNothing(t *testing.T) {
	e := Merge(sb(store.ScopeOrg, Body{Allow: []string{"A"}}), sb(store.ScopeTeam, Body{Allow: []string{}}))
	if !e.Restricted() {
		t.Fatal("an empty allow list is a restriction")
	}
	if got := e.AllowLists(); len(got) != 2 || len(got[1].Patterns) != 0 {
		t.Errorf("AllowLists() = %#v, want the empty team list", got)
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
	if e.AllowLists() != nil {
		t.Errorf("AllowLists() = %v, want nil", e.AllowLists())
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
	if got := e.AllowLists()[0].Patterns; !slices.Equal(got, []string{"a/*"}) {
		t.Errorf("Allow() = %v after input mutation", got)
	}
	if got := e.Deny(); !slices.Equal(got, []string{"a/x"}) {
		t.Errorf("Deny() = %v after input mutation", got)
	}
	if got := e.RequiredMetadata(); !slices.Equal(got, []string{"env"}) {
		t.Errorf("RequiredMetadata() = %v after input mutation", got)
	}
}
