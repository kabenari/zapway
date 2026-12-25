package policy

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

// eff builds an Effective from one key-scope body.
func eff(b Body) *Effective { return Merge(ScopedBody{Scope: store.ScopeKey, ID: "k", Body: b}) }

func TestCheckRequestedAllow(t *testing.T) {
	tests := []struct {
		name  string
		allow []string
		model string
		want  error
	}{
		{"exact slug", []string{"openai/gpt-5"}, "openai/gpt-5", nil},
		{"glob", []string{"azure-prod/*"}, "azure-prod/gpt-5", nil},
		{"nested slug under glob", []string{"huggingface/*"}, "huggingface/meta-llama/Llama-3.1-8B", nil},
		{"no match", []string{"azure-prod/*"}, "openai/gpt-5", ErrModelNotAllowed},
		{"unrestricted allows anything", nil, "whatever/model", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := eff(Body{Allow: tc.allow}).CheckRequested(tc.model); !errors.Is(got, tc.want) {
				t.Errorf("CheckRequested(%q) = %v, want %v", tc.model, got, tc.want)
			}
		})
	}
}

// D5: allow checks only the requested name, so an allowed alias needs no
// entries for its targets.
func TestAliasAllowedWithoutAllowingTargets(t *testing.T) {
	e := eff(Body{Allow: []string{"team-default"}})
	if err := e.CheckRequested("team-default"); err != nil {
		t.Errorf("CheckRequested(team-default) = %v, want nil", err)
	}
	for _, target := range []string{"azure-eastus/gpt-5", "openai/gpt-5"} {
		if err := e.CheckRequested(target); !errors.Is(err, ErrModelNotAllowed) {
			t.Errorf("CheckRequested(%q) = %v, want ErrModelNotAllowed when asked for directly", target, err)
		}
	}
	// Reaching the targets through the alias is not subject to allow: the
	// router never calls CheckRequested for them.
	kept, denied, err := e.FilterTargets([]string{"azure-eastus/gpt-5", "openai/gpt-5"})
	if err != nil || len(denied) != 0 || len(kept) != 2 {
		t.Errorf("FilterTargets = %v, %v, %v; want both kept", kept, denied, err)
	}
}

func TestAliasNotAllowedWhenOnlyTargetsListed(t *testing.T) {
	e := eff(Body{Allow: []string{"azure-eastus/gpt-5", "openai/gpt-5"}})
	if err := e.CheckRequested("team-default"); !errors.Is(err, ErrModelNotAllowed) {
		t.Errorf("CheckRequested(team-default) = %v, want ErrModelNotAllowed", err)
	}
}

func TestAliasGlobCoversAliasNames(t *testing.T) {
	e := eff(Body{Allow: []string{"team-*"}})
	if err := e.CheckRequested("team-default"); err != nil {
		t.Errorf("CheckRequested(team-default) = %v, want nil", err)
	}
	if err := e.CheckRequested("other-default"); !errors.Is(err, ErrModelNotAllowed) {
		t.Errorf("CheckRequested(other-default) = %v, want ErrModelNotAllowed", err)
	}
}

func TestDenyIsAbsoluteOverAllow(t *testing.T) {
	e := eff(Body{Allow: []string{"openai/*"}, Deny: []string{"openai/gpt-5-pro"}})
	if err := e.CheckRequested("openai/gpt-5"); err != nil {
		t.Errorf("CheckRequested(openai/gpt-5) = %v, want nil", err)
	}
	if err := e.CheckRequested("openai/gpt-5-pro"); !errors.Is(err, ErrModelDenied) {
		t.Errorf("CheckRequested(openai/gpt-5-pro) = %v, want ErrModelDenied", err)
	}
}

func TestDenySkipsTargetsBehindAllowedAlias(t *testing.T) {
	e := eff(Body{Allow: []string{"team-default"}, Deny: []string{"openai/*"}})
	if err := e.CheckRequested("team-default"); err != nil {
		t.Fatalf("CheckRequested(team-default) = %v, want nil", err)
	}
	kept, denied, err := e.FilterTargets([]string{"azure-eastus/gpt-5", "openai/gpt-5"})
	if err != nil {
		t.Fatalf("FilterTargets error = %v, want nil", err)
	}
	if want := []string{"azure-eastus/gpt-5"}; !slices.Equal(kept, want) {
		t.Errorf("kept = %v, want %v", kept, want)
	}
	if want := []string{"openai/gpt-5"}; !slices.Equal(denied, want) {
		t.Errorf("denied = %v, want %v", denied, want)
	}
}

func TestDenyAllTargetsGives403Error(t *testing.T) {
	e := eff(Body{Allow: []string{"team-default"}, Deny: []string{"azure-eastus/*", "openai/*"}})
	kept, denied, err := e.FilterTargets([]string{"azure-eastus/gpt-5", "openai/gpt-5"})
	if !errors.Is(err, ErrModelDenied) {
		t.Fatalf("FilterTargets error = %v, want ErrModelDenied", err)
	}
	if len(kept) != 0 {
		t.Errorf("kept = %v, want empty", kept)
	}
	if len(denied) != 2 {
		t.Errorf("denied = %v, want both targets", denied)
	}
}

// The router flattens nested configs to leaf targets; the same deny rules
// apply to each leaf.
func TestDenyNestedConfigTargets(t *testing.T) {
	e := eff(Body{Deny: []string{"huggingface/*", "openai/gpt-5-pro"}})
	leaves := []string{"azure/gpt-5", "huggingface/meta-llama/Llama-3.1-8B", "openai/gpt-5-pro", "openai/gpt-5"}
	kept, denied, err := e.FilterTargets(leaves)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"azure/gpt-5", "openai/gpt-5"}; !slices.Equal(kept, want) {
		t.Errorf("kept = %v, want %v", kept, want)
	}
	if want := []string{"huggingface/meta-llama/Llama-3.1-8B", "openai/gpt-5-pro"}; !slices.Equal(denied, want) {
		t.Errorf("denied = %v, want %v", denied, want)
	}
	if !e.TargetDenied("huggingface/meta-llama/Llama-3.1-8B") || e.TargetDenied("azure/gpt-5") {
		t.Error("TargetDenied disagrees with FilterTargets")
	}
}

func TestDenyMatchesRequestedAliasName(t *testing.T) {
	e := eff(Body{Allow: []string{"team-default"}, Deny: []string{"team-default"}})
	if err := e.CheckRequested("team-default"); !errors.Is(err, ErrModelDenied) {
		t.Errorf("CheckRequested(team-default) = %v, want ErrModelDenied", err)
	}
}

func TestAllowErrorTakesPrecedenceOverDeny(t *testing.T) {
	e := eff(Body{Allow: []string{"openai/*"}, Deny: []string{"azure/*"}})
	if err := e.CheckRequested("azure/gpt-5"); !errors.Is(err, ErrModelNotAllowed) {
		t.Errorf("CheckRequested = %v, want ErrModelNotAllowed", err)
	}
}

func TestFilterTargetsEmptyInput(t *testing.T) {
	kept, denied, err := eff(Body{Deny: []string{"*"}}).FilterTargets(nil)
	if kept != nil || denied != nil || err != nil {
		t.Errorf("FilterTargets(nil) = %v, %v, %v; want nil, nil, nil", kept, denied, err)
	}
}

func TestListableD5(t *testing.T) {
	tests := []struct {
		name    string
		body    Body
		model   string
		targets []string
		want    bool
	}{
		{"plain allowed slug", Body{Allow: []string{"openai/*"}}, "openai/gpt-5", []string{"openai/gpt-5"}, true},
		{"plain denied slug", Body{Deny: []string{"openai/gpt-5"}}, "openai/gpt-5", []string{"openai/gpt-5"}, false},
		{"allowed alias with one live target", Body{Allow: []string{"team-default"}, Deny: []string{"openai/*"}},
			"team-default", []string{"azure-eastus/gpt-5", "openai/gpt-5"}, true},
		{"allowed alias with all targets denied", Body{Allow: []string{"team-default"}, Deny: []string{"azure-eastus/*", "openai/*"}},
			"team-default", []string{"azure-eastus/gpt-5", "openai/gpt-5"}, false},
		{"disallowed alias", Body{Allow: []string{"other"}}, "team-default", []string{"openai/gpt-5"}, false},
		{"unrestricted lists everything not denied", Body{Deny: []string{"x/*"}}, "team-default", []string{"openai/gpt-5"}, true},
		{"unrestricted still hides denied", Body{Deny: []string{"x/*"}}, "x/y", []string{"x/y"}, false},
		{"alias with no targets is not listed", Body{}, "team-default", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := eff(tc.body).Listable(tc.model, tc.targets); got != tc.want {
				t.Errorf("Listable(%q, %v) = %v, want %v", tc.model, tc.targets, got, tc.want)
			}
		})
	}
}

func TestCheckMetadata(t *testing.T) {
	req := eff(Body{RequiredMetadata: []string{"feature", "env"}})

	t.Run("all present passes and extras are ignored", func(t *testing.T) {
		if err := req.CheckMetadata(map[string]string{"feature": "x", "env": "dev", "extra": "y"}); err != nil {
			t.Errorf("CheckMetadata = %v, want nil", err)
		}
	})
	t.Run("missing and empty keys are listed sorted", func(t *testing.T) {
		err := req.CheckMetadata(map[string]string{"feature": ""})
		var me *MissingMetadataError
		if !errors.As(err, &me) {
			t.Fatalf("error = %v, want *MissingMetadataError", err)
		}
		if want := []string{"env", "feature"}; !slices.Equal(me.Keys, want) {
			t.Errorf("Keys = %v, want %v", me.Keys, want)
		}
		if !errors.Is(err, ErrMissingMetadata) {
			t.Error("error does not match ErrMissingMetadata")
		}
	})
	t.Run("nil tags fail when keys are required", func(t *testing.T) {
		if err := req.CheckMetadata(nil); !errors.Is(err, ErrMissingMetadata) {
			t.Errorf("CheckMetadata(nil) = %v, want ErrMissingMetadata", err)
		}
	})
	t.Run("keys are case sensitive", func(t *testing.T) {
		if err := req.CheckMetadata(map[string]string{"Feature": "x", "ENV": "y"}); !errors.Is(err, ErrMissingMetadata) {
			t.Errorf("CheckMetadata = %v, want ErrMissingMetadata", err)
		}
	})
	t.Run("no required keys passes for any tags", func(t *testing.T) {
		if err := eff(Body{}).CheckMetadata(nil); err != nil {
			t.Errorf("CheckMetadata = %v", err)
		}
	})
	t.Run("message holds key names and no values", func(t *testing.T) {
		err := req.CheckMetadata(map[string]string{"feature": "", "other": "SECRET-VALUE"})
		if !strings.Contains(err.Error(), "env") || strings.Contains(err.Error(), "SECRET-VALUE") {
			t.Errorf("message %q", err.Error())
		}
	})
}

func BenchmarkCheckRequested(b *testing.B) {
	e := eff(Body{Allow: []string{"azure-prod/*", "team-*", "openai/gpt-5"}, Deny: []string{"huggingface/*", "openai/gpt-5-pro"}})
	b.ReportAllocs()
	for b.Loop() {
		if err := e.CheckRequested("azure-prod/gpt-5"); err != nil {
			b.Fatal(err)
		}
	}
}
