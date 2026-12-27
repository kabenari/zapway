// Package modelwatch finds set-up models that their provider removed, is
// retiring or does not offer in their region, and models set up twice (WI-66).
//
// It runs beside the request path, never in it, and uses no AI. One goroutine
// reads each provider's model list, keeps the last good copy, and sends each
// problem once through the alert channels. Nothing here changes or disables a
// model.
package modelwatch

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/store"
)

// Kinds of problem.
const (
	KindRemoved       = "removed"
	KindRetiring      = "retiring"
	KindMissingRegion = "missing_region"
	KindDuplicate     = "duplicate"
)

// Where a shutdown date or a suggestion came from.
const (
	FromProvider = "provider"
	FromFeed     = "public_feed"
	FromName     = "similar_name"
)

const (
	day = 24 * time.Hour
	// warnAhead is how early a shutdown date is reported.
	warnAhead = 90 * day
)

// Store is what the watch reads and records.
type Store interface {
	store.ModelWatch
	ListOrgs(ctx context.Context) ([]store.Org, error)
	ListProviders(ctx context.Context, orgID string) ([]store.Provider, error)
	ListModels(ctx context.Context, providerID string) ([]store.Model, error)
	GetSetting(ctx context.Context, key string) (string, error)
}

// Problem is one thing wrong with one upstream model at one destination.
type Problem struct {
	Kind         string
	OrgID        string
	ProviderType string
	Providers    []string // slugs
	Models       []string // "provider/model" as set up
	UpstreamID   string
	Region       string
	// ShutdownAt and DateSource are set when a date is known.
	ShutdownAt time.Time
	DateSource string
	// Stage is "90", "30", "7", "passed" or "legacy" for a retiring model, else "".
	Stage string
	// CheckedAt is when the list behind this was read; zero if none was needed.
	CheckedAt   time.Time
	Replacement *Replacement

	key string
}

// Replacement is a model to consider instead. Prices are nil when unknown.
type Replacement struct {
	UpstreamID            string
	Source                string
	InputNano, OutputNano *int64 // nano-USD per 1M tokens
}

// ProviderStatus says how current the list of one provider is.
type ProviderStatus struct {
	ID, Slug  string
	Supported bool
	// FetchedAt is when the list in use was read; zero if never.
	FetchedAt, AttemptedAt time.Time
	Error                  string
}

// Report is what the watch knows about one org.
type Report struct {
	Problems  []Problem
	Providers []ProviderStatus
}

// entry is one upstream model as cached.
type entry struct {
	ID         string    `json:"id"`
	Deprecated bool      `json:"deprecated,omitempty"`
	ShutdownAt time.Time `json:"shutdown_at,omitzero"`
}

// settings are the provider settings that select a destination.
type settings struct {
	Region    string `json:"region"`
	ProjectID string `json:"project_id"`
	Project   string `json:"project"`
}

func settingsOf(p store.Provider) settings {
	var s settings
	_ = json.Unmarshal(p.Settings, &s) // validated on write
	return s
}

// destination names where a provider's calls go.
func destination(p store.Provider) string {
	s := settingsOf(p)
	return strings.Join([]string{p.Type, strings.TrimRight(strings.ToLower(p.BaseURL), "/"), s.Region, s.ProjectID, s.Project}, "|")
}

// fingerprint changes when a cached list no longer describes p.
func fingerprint(p store.Provider) string {
	sum := sha256.Sum256([]byte(p.Type + "\x00" + p.BaseURL + "\x00" + string(p.Settings)))
	return hex.EncodeToString(sum[:])
}

// regional are the types whose model list is per region.
func regional(providerType string) bool { return providerType == "bedrock" || providerType == "vertex" }

var (
	profilePrefix = regexp.MustCompile(`^(us|eu|apac|global|us-gov|jp|au|ca)\.`)
	dateSuffix    = regexp.MustCompile(`^-\d{8}$`)
)

// find looks upstream up in a provider's list. judged is false when the list
// cannot say whether it exists.
func find(providerType, upstream string, list []entry) (e entry, found, judged bool) {
	want := upstream
	switch providerType {
	case "bedrock":
		if strings.HasPrefix(want, "arn:") {
			return entry{}, false, false
		}
		want = profilePrefix.ReplaceAllString(want, "")
	case "anthropic":
		if strings.HasSuffix(want, "-latest") {
			return entry{}, false, false
		}
	}
	for _, m := range list {
		if m.ID == upstream || m.ID == want || m.ID == upstream+":latest" {
			return m, true, true
		}
	}
	if providerType == "anthropic" {
		for _, m := range list {
			if rest, ok := strings.CutPrefix(m.ID, upstream); ok && dateSuffix.MatchString(rest) {
				return m, true, true
			}
		}
	}
	return entry{}, false, true
}

// stage names how close a shutdown is; "" when it is not yet worth a warning.
func stage(at, now time.Time, deprecated bool) string {
	if at.IsZero() {
		if deprecated {
			return "legacy"
		}
		return ""
	}
	switch left := at.Sub(now); {
	case left <= 0:
		return "passed"
	case left <= 7*day:
		return "7"
	case left <= 30*day:
		return "30"
	case left <= warnAhead:
		return "90"
	}
	return ""
}

// Deps are what a report is built from. Store is required.
type Deps struct {
	Store   Store
	Pricing *pricing.Catalog // nil is usable
	Now     func() time.Time // default time.Now
}

// configured is one enabled model of an enabled provider.
type configured struct {
	p store.Provider
	m store.Model
}

// Build computes the problems of one org from its settings and the cached
// lists. It reads the store only.
func Build(ctx context.Context, d Deps, orgID string) (Report, error) {
	now := time.Now()
	if d.Now != nil {
		now = d.Now()
	}
	var out Report
	listings, err := d.Store.ListModelListings(ctx)
	if err != nil {
		return out, err
	}
	cached := map[string]store.ModelListing{}
	for _, l := range listings {
		cached[l.Source] = l
	}
	feed, err := feedEntries(ctx, d.Store, cached[sourceFeed])
	if err != nil {
		return out, err
	}
	providers, err := d.Store.ListProviders(ctx, orgID)
	if err != nil {
		return out, err
	}

	problems := map[string]*Problem{}
	add := func(p Problem, c configured) {
		have, ok := problems[p.key]
		if !ok {
			have = &p
			problems[p.key] = have
		}
		slug := c.p.Slug + "/" + c.m.Name
		if !slices.Contains(have.Models, slug) {
			have.Models = append(have.Models, slug)
		}
		if !slices.Contains(have.Providers, c.p.Slug) {
			have.Providers = append(have.Providers, c.p.Slug)
		}
	}
	same := map[string][]configured{} // destination and upstream id
	for _, p := range providers {
		if !p.Enabled {
			continue
		}
		models, err := d.Store.ListModels(ctx, p.ID)
		if err != nil {
			return out, err
		}
		l := cached[p.ID]
		if l.Fingerprint != fingerprint(p) {
			l = store.ModelListing{} // read from somewhere else
		}
		var list []entry
		if len(l.Models) > 0 {
			if err := json.Unmarshal(l.Models, &list); err != nil {
				return out, fmt.Errorf("cached list of %s: %w", p.Slug, err)
			}
		}
		out.Providers = append(out.Providers, ProviderStatus{ID: p.ID, Slug: p.Slug, Supported: !l.Unsupported,
			FetchedAt: l.FetchedAt, AttemptedAt: l.AttemptedAt, Error: l.Error})
		region := settingsOf(p).Region
		dest := destination(p)
		usable := !l.FetchedAt.IsZero() && len(list) > 0
		for _, m := range models {
			if !m.Enabled {
				continue
			}
			c := configured{p, m}
			same[dest+"|"+m.UpstreamID] = append(same[dest+"|"+m.UpstreamID], c)
			known, inFeed := feed.lookup(p, m.UpstreamID)
			var listed entry
			found, judged := false, false
			if usable {
				listed, found, judged = find(p.Type, m.UpstreamID, list)
			}
			problem := Problem{OrgID: orgID, ProviderType: p.Type, UpstreamID: m.UpstreamID, Region: region}
			if usable {
				problem.CheckedAt = l.FetchedAt
			}
			if inFeed && !known.ShutdownAt.IsZero() {
				problem.ShutdownAt, problem.DateSource = known.ShutdownAt, FromFeed
			}
			// A model edited after the list was read is not judged by it.
			if judged && !found && !m.UpdatedAt.After(l.FetchedAt) {
				problem.Kind = KindRemoved
				if region != "" && regional(p.Type) {
					problem.Kind = KindMissingRegion
				}
			} else {
				if !listed.ShutdownAt.IsZero() {
					problem.ShutdownAt, problem.DateSource = listed.ShutdownAt, FromProvider
				}
				if problem.Stage = stage(problem.ShutdownAt, now, listed.Deprecated); problem.Stage == "" {
					continue
				}
				problem.Kind = KindRetiring
				if problem.DateSource == "" {
					problem.DateSource = FromProvider
				}
			}
			problem.key = strings.Join([]string{orgID, problem.Kind, dest, m.UpstreamID}, "|")
			if _, ok := problems[problem.key]; !ok {
				problem.Replacement = replacement(d.Pricing, p, models, m.UpstreamID, known.Replacements, list)
			}
			add(problem, c)
		}
	}
	for key, group := range same {
		if len(group) < 2 {
			continue
		}
		first := group[0]
		p := Problem{Kind: KindDuplicate, OrgID: orgID, ProviderType: first.p.Type, UpstreamID: first.m.UpstreamID,
			Region: settingsOf(first.p).Region, key: orgID + "|" + KindDuplicate + "|" + key}
		for _, c := range group {
			add(p, c)
		}
	}
	for _, p := range problems {
		slices.Sort(p.Models)
		slices.Sort(p.Providers)
		out.Problems = append(out.Problems, *p)
	}
	slices.SortFunc(out.Problems, func(a, b Problem) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Models[0], b.Models[0]))
	})
	return out, nil
}

// replacement picks a model to suggest: the feed's if the provider lists it (or
// has no list), else the listed model with the closest name.
func replacement(catalogue *pricing.Catalog, p store.Provider, models []store.Model, upstream string, fromFeed []string, list []entry) *Replacement {
	var pick, source string
	for _, id := range fromFeed {
		if id == upstream {
			continue
		}
		if _, found, judged := find(p.Type, id, list); len(list) == 0 || (judged && found) {
			pick, source = id, FromFeed
			break
		}
	}
	if pick == "" {
		prefix := ""
		if p.Type == "bedrock" {
			prefix = profilePrefix.FindString(upstream)
		}
		best := 1 // at least two shared name parts
		for _, m := range list {
			if m.ID == strings.TrimPrefix(upstream, prefix) || m.Deprecated || !m.ShutdownAt.IsZero() {
				continue
			}
			// Among equals the later name wins, which is usually the newer one.
			if n := shared(strings.TrimPrefix(upstream, prefix), m.ID); n > best || (n == best && pick != "" && m.ID > pick) {
				best, pick, source = n, m.ID, FromName
			}
		}
		if pick != "" {
			pick = prefix + pick
		}
	}
	if pick == "" {
		return nil
	}
	var override pricing.Rates
	for _, m := range models {
		if m.UpstreamID == pick {
			override, _ = pricing.ParseModelOverride(m.PricingOverride)
		}
	}
	r := &Replacement{UpstreamID: pick, Source: source}
	if rates, priced := catalogue.Resolve(p.Type, pick, override); priced {
		r.InputNano, r.OutputNano = &rates.Input, &rates.Output
	}
	return r
}

// shared counts the leading name parts a and b have in common.
func shared(a, b string) int {
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune("-.:/_", r) })
	}
	x, y, n := split(a), split(b), 0
	for n < len(x) && n < len(y) && x[n] == y[n] {
		n++
	}
	return n
}

// onVendorHost reports whether p calls the vendor's own API, so that the
// vendor's retirement dates apply to it.
func onVendorHost(p store.Provider, host string) bool {
	if p.BaseURL == "" {
		return true
	}
	u, err := url.Parse(p.BaseURL)
	return err == nil && strings.EqualFold(u.Hostname(), host)
}
