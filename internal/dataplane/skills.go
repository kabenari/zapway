package dataplane

// What the built-in skill tools (internal/tools, WI-68) read about the key that
// pays for a run. Everything comes from the snapshot.

import (
	"errors"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/snapshot"
)

// KeyModel is a model a key may use, with its prices in nano-USD per 1M tokens.
// Priced is false when the gateway has no price for it.
type KeyModel struct {
	Slug                           string
	Priced                         bool
	InputNano, OutputNano          int64
	CachedInputNano                int64
	PerMinuteNano, PerMillionChars int64
}

// KeyInfo is a key's limits as enforced, org and team policies included.
type KeyInfo struct {
	KeyID, OrgID, TeamID string
	RPM, TPM             int64
	Denied               []string
	AllowLists           [][]string // a model must pass every one
	ExpiresAt            time.Time
	SharedBudgetIDs      []string
	RequestLogging       bool
	// Skills is what the policies say about skill runs; nil says nothing.
	Skills        *bool
	ZeroRetention bool
}

// KeyModels lists the concrete models the key may use, sorted by name. ok is
// false for a key that is unknown, disabled or expired, or whose policy cannot
// be read.
func (g *Gateway) KeyModels(keyID string) (out []KeyModel, ok bool) {
	h := g.chat
	snap := h.snaps.Current()
	key, ok := liveKey(snap, keyID, h.now())
	if !ok {
		return nil, false
	}
	eff, err := h.policy.Resolve(snap, key)
	if err != nil {
		return nil, false
	}
	out = []KeyModel{}
	for _, ref := range snap.OrgModels(key.OrgID) {
		if !eff.Listable(ref.Slug, []string{ref.Slug}) {
			continue
		}
		rates, _ := h.pricing.Resolve(ref.Provider.Type, ref.Model.UpstreamID, ref.Model.Pricing)
		out = append(out, KeyModel{Slug: ref.Slug, Priced: rates.Priced(), InputNano: rates.Input, OutputNano: rates.Output,
			CachedInputNano: rates.CachedInput, PerMinuteNano: rates.PerMinute, PerMillionChars: rates.PerMChar})
	}
	return out, true
}

// KeyInfo reports a usable key's limits; ok is false as for KeyModels.
func (g *Gateway) KeyInfo(keyID string) (KeyInfo, bool) {
	h := g.chat
	snap := h.snaps.Current()
	key, ok := liveKey(snap, keyID, h.now())
	if !ok {
		return KeyInfo{}, false
	}
	eff, err := h.policy.Resolve(snap, key)
	if err != nil {
		return KeyInfo{}, false
	}
	info := KeyInfo{KeyID: key.ID, OrgID: key.OrgID, TeamID: key.TeamID, RPM: eff.RPM(), TPM: eff.TPM(),
		Denied: eff.Deny(), ExpiresAt: key.ExpiresAt, RequestLogging: eff.Tracing(), ZeroRetention: eff.ZeroRetention(), Skills: eff.Skills()}
	for _, l := range eff.AllowLists() {
		info.AllowLists = append(info.AllowLists, l.Patterns)
	}
	info.SharedBudgetIDs = sharedIDs(snap.SharedBudgets(key.ID))
	return info, true
}

func sharedIDs(list []*snapshot.SharedBudget) []string {
	out := make([]string, 0, len(list))
	for _, b := range list {
		out = append(out, b.ID)
	}
	return out
}

// SourceSkill is the TagSource value of a skill run's model calls. Their bodies
// are never request logged, and they never count toward a trigger.
const SourceSkill = "skill"

// SkillPrice reports what model costs a skill run paid by the key. The rules
// are those of a benchmark: a usable key with complete limits that keeps data,
// no routing config or required metadata, and a concrete, allowed, priced
// model. The error is a *BenchmarkRefusal.
func (g *Gateway) SkillPrice(keyID, model string) (pricing.Rates, error) {
	rates, err := g.BenchmarkPrice(keyID, "", model)
	var refusal *BenchmarkRefusal
	if errors.As(err, &refusal) {
		words := strings.NewReplacer("run a benchmark", "run a skill", "benchmarks", "skill runs")
		return pricing.Rates{}, benchRefuse(refusal.Code, words.Replace(refusal.Message))
	}
	if info, ok := g.KeyInfo(keyID); ok && info.Skills != nil && !*info.Skills {
		return pricing.Rates{}, benchRefuse("skills_not_allowed", "a policy of this key does not allow skills")
	}
	return rates, err
}
