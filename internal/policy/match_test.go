package policy

import (
	"strings"
	"testing"
	"time"
)

func TestMatchNameExportedAgreesWithInternal(t *testing.T) {
	for _, c := range []struct{ pat, name string }{
		{"team-*", "team-default"}, {"openai/*", "openai/gpt-5"}, {"a", "b"}, {"*", ""},
	} {
		if MatchName(c.pat, c.name) != matchName(c.pat, c.name) {
			t.Errorf("MatchName(%q, %q) disagrees with matchName", c.pat, c.name)
		}
	}
}

func TestMatchName(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		in      string
		want    bool
	}{
		{"exact match", "openai/gpt-5", "openai/gpt-5", true},
		{"exact mismatch", "openai/gpt-5", "openai/gpt-4", false},
		{"prefix is not a match", "openai/gpt", "openai/gpt-5", false},
		{"longer name than pattern is not a match", "openai/gpt-5", "openai/gpt-5-pro", false},
		{"provider glob matches model", "azure-prod/*", "azure-prod/gpt-5", true},
		{"provider glob matches empty tail", "azure-prod/*", "azure-prod/", true},
		{"provider glob does not match sibling provider", "azure-prod/*", "azure-prod2/gpt-5", false},
		{"provider glob does not match other provider", "azure-prod/*", "openai/gpt-5", false},
		{"glob crosses slash for nested ids", "huggingface/*", "huggingface/meta-llama/Llama-3.1-8B", true},
		{"star alone matches everything", "*", "openai/gpt-5", true},
		{"star alone matches an alias", "*", "team-default", true},
		{"star alone matches empty", "*", "", true},
		{"double star behaves like one", "**", "a/b/c", true},
		{"middle stars", "a*b*c", "aXXbYYc", true},
		{"middle stars require order", "a*b*c", "aXXcYYb", false},
		{"infix glob", "*gpt*", "openai/gpt-5-pro", true},
		{"infix glob misses", "*gpt*", "openai/llama", false},
		{"suffix glob", "*-pro", "openai/gpt-5-pro", true},
		{"alias glob", "team-*", "team-default", true},
		{"case sensitive", "OpenAI/*", "openai/gpt-5", false},
		{"question mark is literal", "a?c", "abc", false},
		{"question mark matches itself", "a?c", "a?c", true},
		{"bracket class is literal", "[a]", "a", false},
		{"bracket matches itself", "[a]", "[a]", true},
		{"backslash is literal", `a\*`, `a\xyz`, true},
		{"empty name against literal", "a", "", false},
		{"empty pattern against empty name", "", "", true},
		{"empty pattern against name", "", "a", false},
		{"backtracking over repeated prefix", "*ab", "aab", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchName(tc.pattern, tc.in); got != tc.want {
				t.Errorf("matchName(%q, %q) = %v, want %v", tc.pattern, tc.in, got, tc.want)
			}
		})
	}
}

func TestMatchNamePathologicalPatternIsFast(t *testing.T) {
	pattern := "*a*a*a*a*a*a*a*b"
	name := strings.Repeat("a", 10_000)
	start := time.Now()
	if matchName(pattern, name) {
		t.Fatal("pattern needs a 'b' the name does not have; want no match")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("matching took %v; want no catastrophic backtracking", d)
	}
}

func FuzzMatchName(f *testing.F) {
	for _, s := range [][2]string{{"*", "a"}, {"a*b", "axb"}, {"", ""}, {"huggingface/*", "huggingface/x/y"}, {"x", "x"}} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, pattern, name string) {
		got := matchName(pattern, name)
		if !strings.Contains(pattern, "*") && got != (pattern == name) {
			t.Fatalf("matchName(%q, %q) = %v; a pattern without '*' must equal string equality", pattern, name, got)
		}
		if pattern == "*" && !got {
			t.Fatalf("'*' must match %q", name)
		}
	})
}
