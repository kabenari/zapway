package pricing

import (
	"testing"

	"github.com/zapway/zapway/internal/canonical"
)

// Hand-worked audio prices: 90 s at 0.006 USD a minute is 0.009 USD, and 2500
// characters at 15 USD per 1M is 0.0375 USD.
func TestAudioCost(t *testing.T) {
	r, err := ParseModelOverride([]byte(`{"per_minute":0.006,"per_million_characters":15}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		usage canonical.Usage
		want  int64
	}{
		{canonical.Usage{AudioMillis: 90_000}, 9_000_000},
		{canonical.Usage{Characters: 2500}, 37_500_000},
		{canonical.Usage{AudioMillis: 1}, 100},
		{canonical.Usage{PromptTokens: 10}, 0},
	} {
		if got := r.Cost(tt.usage); got != tt.want {
			t.Errorf("Cost(%+v) = %d, want %d", tt.usage, got, tt.want)
		}
	}
	tokens := NewRates(1, 1)
	if !r.PricedFor(UnitSpeech) || !r.PricedFor(UnitTranscription) || r.PricedFor(UnitTokens) {
		t.Error("audio rates")
	}
	if tokens.PricedFor(UnitSpeech) || !tokens.PricedFor(UnitTranscription) || !tokens.PricedFor(UnitTokens) {
		t.Error("token rates")
	}
}

func TestCatalogAudioEntry(t *testing.T) {
	if _, err := ParseCatalog([]byte("version: 1\ncurrency: USD\nupdated: 2026-01-01\nmodels:\n  - {provider: openai, id: tts, per_million_characters: 15}\n  - {provider: deepgram, id: nova, per_minute: 0.0043}\n")); err != nil {
		t.Fatal(err)
	}
}
