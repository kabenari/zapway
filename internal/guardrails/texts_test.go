package guardrails

import (
	"errors"
	"slices"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
)

// TestTextsAndReplace: each text is listed once in the order of sorted keys, a
// change reaches every place it stands, and a signed block may not change.
func TestTextsAndReplace(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"two"},{"role":"user","content":" "},{"role":"user","content":"one"},{"role":"user","content":"two"}]}`)
	got, err := Texts(canonical.SurfaceChatCompletions, false, body)
	if err != nil || !slices.Equal(got, []string{"two", "one"}) {
		t.Fatalf("texts = %q, %v", got, err)
	}
	out, err := Replace(canonical.SurfaceChatCompletions, false, body, got, []string{"2", "1"})
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := Texts(canonical.SurfaceChatCompletions, false, out); !slices.Equal(after, []string{"2", "1"}) {
		t.Errorf("after = %q in %s", after, out)
	}
	signed := []byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"secret","signature":"s"}]}]}`)
	texts, err := Texts(canonical.SurfaceMessages, false, signed)
	if err != nil || !slices.Contains(texts, "secret") {
		t.Fatalf("texts = %q, %v", texts, err)
	}
	to := slices.Clone(texts)
	to[slices.Index(texts, "secret")] = "other"
	if _, err := Replace(canonical.SurfaceMessages, false, signed, texts, to); !errors.Is(err, ErrFixed) {
		t.Errorf("signed block = %v", err)
	}
}
