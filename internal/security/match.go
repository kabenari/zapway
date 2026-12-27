package security

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/zapway/zapway/internal/store"
)

const kindVulnerable = "vulnerable_component"

// canonical turns a version into the form semver compares.
func canonical(v string) (string, bool) {
	v = "v" + strings.TrimPrefix(v, "v")
	return v, semver.IsValid(v)
}

// compare orders two advisory versions; "0" is before everything.
func compare(a, b string) int {
	x, _ := canonical(a)
	y, _ := canonical(b)
	return semver.Compare(x, y)
}

// affects reports whether version v is affected, and the first version after v
// that fixes it, "" when none is listed.
func (a advisory) affects(v string) (bool, string) {
	hit, fixed := slices.ContainsFunc(a.Versions, func(x string) bool { return compare(x, v) == 0 }), ""
	for _, events := range a.Ranges {
		// OSV: walk the events in version order.
		sorted := slices.SortedFunc(slices.Values(events), func(x, y bounds) int {
			return compare(x.version(), y.version())
		})
		in := false
		for _, e := range sorted {
			switch {
			case e.Introduced == "0" || (e.Introduced != "" && compare(v, e.Introduced) >= 0):
				in = true
			case e.Fixed != "" && compare(v, e.Fixed) >= 0, e.LastAffected != "" && compare(v, e.LastAffected) > 0:
				in = false
			}
		}
		if !in {
			continue
		}
		hit = true
		for _, e := range sorted {
			if e.Fixed != "" && compare(e.Fixed, v) > 0 {
				fixed = e.Fixed
				break
			}
		}
	}
	return hit, fixed
}

func (b bounds) version() string { return b.Introduced + b.Fixed + b.LastAffected }

// match is one vulnerability of one component, from every advisory that
// shares an id or alias.
type match struct {
	component              Component
	ids                    map[string]bool
	summary, url, severity string
	fixed                  string
}

var severityRank = map[string]int{"low": 1, "moderate": 2, "medium": 2, "": 2, "high": 3, "critical": 4}

func matches(cs []Component, advisories []advisory) []*match {
	byPackage := map[string][]advisory{}
	for _, a := range advisories {
		k := a.Ecosystem + " " + a.Package
		byPackage[k] = append(byPackage[k], a)
	}
	var out []*match
	for _, c := range cs {
		var found []*match
		for _, a := range byPackage[c.Ecosystem+" "+c.Name] {
			hit, fixed := a.affects(c.Version)
			if !hit {
				continue
			}
			severity := strings.ToLower(a.Severity)
			// A malicious package is as bad as it gets.
			if strings.HasPrefix(a.ID, "MAL-") {
				severity = "critical"
			}
			m := &match{component: c, ids: map[string]bool{a.ID: true}, summary: a.Summary, url: a.URL, severity: severity, fixed: fixed}
			for _, id := range a.Aliases {
				m.ids[id] = true
			}
			found = slices.DeleteFunc(found, func(old *match) bool {
				for id := range old.ids {
					if m.ids[id] {
						m.merge(old)
						return true
					}
				}
				return false
			})
			found = append(found, m)
		}
		out = append(out, found...)
	}
	return out
}

func (m *match) merge(o *match) {
	maps.Copy(m.ids, o.ids)
	if m.summary == "" {
		m.summary, m.url = o.summary, o.url
	}
	if o.severity != "" && (m.severity == "" || severityRank[o.severity] > severityRank[m.severity]) {
		m.severity = o.severity
	}
	// The higher fixed version satisfies both.
	if m.fixed == "" || (o.fixed != "" && compare(o.fixed, m.fixed) > 0) {
		m.fixed = o.fixed
	}
}

// vulnerabilities matches the stored advisories against the components. It
// makes no outside call.
func (w *Worker) vulnerabilities(ctx context.Context, now time.Time) ([]finding, error) {
	feeds, err := w.o.Store.ListAdvisoryFeeds(ctx)
	if err != nil {
		return nil, err
	}
	var all []advisory
	var oldest time.Time
	for _, f := range feeds {
		var list []advisory
		if err := json.Unmarshal(f.Advisories, &list); err != nil {
			return nil, fmt.Errorf("advisory feed %s: %w", f.Source, err)
		}
		all = append(all, list...)
		if !f.FetchedAt.IsZero() && (oldest.IsZero() || f.FetchedAt.Before(oldest)) {
			oldest = f.FetchedAt
		}
	}
	var out []finding
	for _, m := range matches(w.components, all) {
		ids := slices.Sorted(maps.Keys(m.ids))
		c := m.component
		sev := store.SeverityMedium
		switch rank := severityRank[m.severity]; {
		case rank >= severityRank["high"]:
			sev = store.SeverityHigh
		case rank == severityRank["low"]:
			sev = store.SeverityLow
		}
		fix := "no fixed version is listed"
		if m.fixed != "" {
			fix = "fixed in " + m.fixed
		}
		name := c.Name
		if name == "stdlib" {
			name = "Go standard library"
		}
		out = append(out, finding{kind: kindVulnerable, severity: sev, subjectType: "component",
			subjectID: c.Ecosystem + ":" + c.Name, dedup: fmt.Sprintf("vuln:%s:%s@%s:%s", c.Ecosystem, c.Name, c.Version, ids[0]),
			title: fmt.Sprintf("%s %s has a reported vulnerability (%s): %s", name, c.Version, ids[0], fix),
			detail: map[string]any{"ecosystem": c.Ecosystem, "component": c.Name, "version": c.Version, "fixed_version": m.fixed,
				"ids": ids, "summary": m.summary, "url": m.url, "advisories_fetched_at": oldest.UTC().Format(time.RFC3339)},
			seen: now})
	}
	return out, nil
}
