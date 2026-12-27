package modelwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// SettingPublicFeed is the instance setting that allows the public retirement
// feed to be downloaded and used: "on" allows it, anything else, or no setting,
// does not.
const SettingPublicFeed = "model_watch.public_feed"

// FeedURL is the public retirement feed: a community-run JSON Feed of the
// vendors' deprecation pages, MIT licensed
// (https://github.com/deprecations/deprecations-rss, checked 27 December 2026).
// It is read with a plain GET, so a request says nothing about this
// installation. Each date comes from it as is; none is added here.
const FeedURL = "https://deprecations.info/v1/feed.json"

const (
	sourceFeed = "feed"
	maxFeed    = 8 << 20
)

// vendors maps a provider type to its name in the feed and its API host. Only
// types whose feed name was checked are listed.
var vendors = map[string]struct{ name, host string }{
	"openai":    {"OpenAI", "api.openai.com"},
	"anthropic": {"Anthropic", "api.anthropic.com"},
	"gemini":    {"Google", "generativelanguage.googleapis.com"},
}

// feedEntry is what is kept of one feed item.
type feedEntry struct {
	Vendor       string    `json:"vendor"`
	ID           string    `json:"id"`
	ShutdownAt   time.Time `json:"shutdown_at,omitzero"`
	Replacements []string  `json:"replacements,omitempty"`
}

type feedIndex map[[2]string]feedEntry

func (f feedIndex) lookup(p store.Provider, id string) (feedEntry, bool) {
	v, ok := vendors[p.Type]
	if !ok || !onVendorHost(p, v.host) {
		return feedEntry{}, false
	}
	e, ok := f[[2]string{v.name, id}]
	return e, ok
}

func feedAllowed(ctx context.Context, st Store) (bool, error) {
	v, err := st.GetSetting(ctx, SettingPublicFeed)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return v == "on", err
}

// feedEntries is the cached feed, empty while the feed is not allowed.
func feedEntries(ctx context.Context, st Store, l store.ModelListing) (feedIndex, error) {
	allowed, err := feedAllowed(ctx, st)
	if err != nil || !allowed || len(l.Models) == 0 {
		return nil, err
	}
	var list []feedEntry
	if err := json.Unmarshal(l.Models, &list); err != nil {
		return nil, fmt.Errorf("cached feed: %w", err)
	}
	out := feedIndex{}
	for _, e := range list {
		out[[2]string{e.Vendor, e.ID}] = e
	}
	return out, nil
}

// downloadFeed reads the feed. A feed with no usable item is an error, so that
// it never replaces a good copy.
func downloadFeed(ctx context.Context, rt http.RoundTripper) ([]feedEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, FeedURL, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Items []struct {
			Deprecation struct {
				Provider     string   `json:"provider"`
				ModelID      string   `json:"model_id"`
				Shutdown     string   `json:"shutdown_date"`
				Replacements []string `json:"replacement_models"`
			} `json:"_deprecation"`
		} `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxFeed)).Decode(&doc); err != nil {
		return nil, err
	}
	out := []feedEntry{}
	for _, it := range doc.Items {
		d := it.Deprecation
		known := slices.ContainsFunc([]string{"openai", "anthropic", "gemini"}, func(t string) bool { return vendors[t].name == d.Provider })
		if !known || d.ModelID == "" {
			continue
		}
		e := feedEntry{Vendor: d.Provider, ID: d.ModelID, Replacements: d.Replacements}
		if t, err := time.Parse(time.DateOnly, d.Shutdown); err == nil {
			e.ShutdownAt = t
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		return nil, errors.New("the feed holds no usable entry")
	}
	return out, nil
}
