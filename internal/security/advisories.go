package security

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// SettingAdvisoryDownloads is the instance setting that allows the advisory
// downloads: "on" allows them, anything else, or no setting, does not.
const SettingAdvisoryDownloads = "security.advisory_downloads"

// The sources. They are downloaded whole with a plain GET, so a request says
// nothing about this installation.
const (
	sourceOSVGo  = "osv-go"
	sourceOSVNPM = "osv-npm"
	sourceGitHub = "github-zapway"

	urlOSVGo  = "https://osv-vulnerabilities.storage.googleapis.com/Go/all.zip"
	urlOSVNPM = "https://osv-vulnerabilities.storage.googleapis.com/npm/all.zip"
	urlGitHub = "https://api.github.com/repos/zapway/zapway/security-advisories?per_page=100"
)

const (
	refreshEvery    = 24 * time.Hour
	retryEvery      = time.Hour
	refreshTick     = time.Minute
	downloadTimeout = 15 * time.Minute
	maxArchive      = 1 << 30 // the npm archive is about 230 MB
	maxEntry        = 8 << 20
	maxListing      = 8 << 20
)

// advisory is one advisory as it applies to one package, the stored form.
type advisory struct {
	ID        string     `json:"id"`
	Aliases   []string   `json:"aliases,omitempty"`
	Summary   string     `json:"summary,omitempty"`
	Severity  string     `json:"severity,omitempty"`
	URL       string     `json:"url,omitempty"`
	Ecosystem string     `json:"ecosystem"`
	Package   string     `json:"package"`
	Ranges    [][]bounds `json:"ranges,omitempty"`
	Versions  []string   `json:"versions,omitempty"`
}

// bounds is one OSV range event; exactly one field is set.
type bounds struct {
	Introduced   string `json:"introduced,omitempty"`
	Fixed        string `json:"fixed,omitempty"`
	LastAffected string `json:"last_affected,omitempty"`
}

// Refresh downloads the sources that are due, when an admin allows it, and
// reports whether any new copy was stored. A failed download keeps the copy
// and its age.
func (w *Worker) Refresh(ctx context.Context) (bool, error) {
	allowed, err := w.o.Store.GetSetting(ctx, SettingAdvisoryDownloads)
	if errors.Is(err, store.ErrNotFound) || (err == nil && allowed != "on") {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	stored, err := w.o.Store.ListAdvisoryFeeds(ctx)
	if err != nil {
		return false, err
	}
	feeds := map[string]store.AdvisoryFeed{}
	for _, f := range stored {
		feeds[f.Source] = f
	}
	wanted := map[string]bool{}
	for _, c := range w.components {
		wanted[c.Ecosystem+" "+c.Name] = true
	}
	hash, fetched := namesHash(w.components), false
	var errs []error
	for _, source := range []string{sourceOSVGo, sourceOSVNPM, sourceGitHub} {
		f, now := feeds[source], w.o.Now().UTC()
		wait := refreshEvery
		if f.Error != "" {
			wait = retryEvery
		}
		changed := f.Error == "" && f.ComponentsHash != hash
		if !f.AttemptedAt.IsZero() && !changed && now.Sub(f.AttemptedAt) < wait {
			continue
		}
		f.Source, f.AttemptedAt = source, now
		found, err := w.download(ctx, source, wanted)
		if ctx.Err() != nil {
			return fetched, ctx.Err()
		}
		if err == nil {
			f.Advisories, err = json.Marshal(found)
		}
		if err == nil {
			f.FetchedAt, f.ComponentsHash, f.Error, fetched = now, hash, "", true
		} else {
			f.Error = "the download failed; see the gateway log"
			errs = append(errs, fmt.Errorf("%s: %w", source, err))
		}
		if err := w.o.Store.SaveAdvisoryFeed(ctx, f); err != nil {
			errs = append(errs, err)
		}
	}
	return fetched, errors.Join(errs...)
}

// get sends a GET with no query, body or header of ours. It follows no
// redirect: the sources are fixed.
func (w *Worker) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: w.o.Transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return client.Do(req)
}

func (w *Worker) download(ctx context.Context, source string, wanted map[string]bool) ([]advisory, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	url := map[string]string{sourceOSVGo: urlOSVGo, sourceOSVNPM: urlOSVNPM, sourceGitHub: urlGitHub}[source]
	resp, err := w.get(ctx, url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	// GitHub answers 404 while the repository is not public: nothing published.
	if source == sourceGitHub && resp.StatusCode == http.StatusNotFound {
		return []advisory{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if source == sourceGitHub {
		return readGitHub(io.LimitReader(resp.Body, maxListing))
	}

	// A zip needs random access, so it goes to a file first.
	const pattern = "zapway-advisories-*.zip"
	tmp, err := os.CreateTemp(w.o.TempDir, pattern)
	if err != nil && w.o.TempDir != "" {
		tmp, err = os.CreateTemp("", pattern)
	}
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()
	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxArchive+1))
	if err != nil {
		return nil, err
	}
	if n > maxArchive {
		return nil, errors.New("the archive is too large")
	}
	zr, err := zip.NewReader(tmp, n)
	if err != nil {
		return nil, err
	}
	return readOSV(ctx, zr, wanted)
}

type osvEntry struct {
	ID               string   `json:"id"`
	Aliases          []string `json:"aliases"`
	Summary          string   `json:"summary"`
	Withdrawn        string   `json:"withdrawn"`
	DatabaseSpecific struct {
		Severity string `json:"severity"`
	} `json:"database_specific"`
	Affected []struct {
		Package struct {
			Ecosystem string `json:"ecosystem"`
			Name      string `json:"name"`
		} `json:"package"`
		Ranges []struct {
			Type   string   `json:"type"`
			Events []bounds `json:"events"`
		} `json:"ranges"`
		Versions []string `json:"versions"`
	} `json:"affected"`
}

// readOSV keeps the advisories that name a wanted package. An archive with no
// readable entry is an error, so that it never replaces a good copy.
func readOSV(ctx context.Context, zr *zip.Reader, wanted map[string]bool) ([]advisory, error) {
	out, read := []advisory{}, 0
	for _, f := range zr.File {
		if path.Ext(f.Name) != ".json" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var e osvEntry
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		err = json.NewDecoder(io.LimitReader(r, maxEntry)).Decode(&e)
		_ = r.Close()
		if err != nil || e.ID == "" {
			continue
		}
		read++
		if e.Withdrawn != "" {
			continue
		}
		for _, a := range e.Affected {
			if !wanted[a.Package.Ecosystem+" "+a.Package.Name] {
				continue
			}
			v := advisory{ID: e.ID, Aliases: e.Aliases, Summary: e.Summary, Severity: e.DatabaseSpecific.Severity,
				URL: "https://osv.dev/vulnerability/" + e.ID, Ecosystem: a.Package.Ecosystem, Package: a.Package.Name,
				Versions: a.Versions}
			for _, r := range a.Ranges {
				if r.Type == "SEMVER" || r.Type == "ECOSYSTEM" {
					v.Ranges = append(v.Ranges, r.Events)
				}
			}
			out = append(out, v)
		}
	}
	if read == 0 {
		return nil, errors.New("the archive holds no advisories")
	}
	return out, nil
}

// readGitHub reads the gateway's own repository advisories.
func readGitHub(r io.Reader) ([]advisory, error) {
	var list []struct {
		ID              string `json:"ghsa_id"`
		CVE             string `json:"cve_id"`
		Summary         string `json:"summary"`
		Severity        string `json:"severity"`
		URL             string `json:"html_url"`
		State           string `json:"state"`
		Withdrawn       string `json:"withdrawn_at"`
		Vulnerabilities []struct {
			Range string `json:"vulnerable_version_range"`
		} `json:"vulnerabilities"`
	}
	if err := json.NewDecoder(r).Decode(&list); err != nil {
		return nil, err
	}
	out := []advisory{}
	for _, e := range list {
		if e.State != "published" || e.Withdrawn != "" {
			continue
		}
		for _, v := range e.Vulnerabilities {
			a := advisory{ID: e.ID, Summary: e.Summary, Severity: e.Severity, URL: e.URL,
				Ecosystem: ecoGo, Package: gatewayModule}
			if e.CVE != "" {
				a.Aliases = []string{e.CVE}
			}
			ranges, exact := githubRange(v.Range)
			a.Ranges, a.Versions = ranges, exact
			out = append(out, a)
		}
	}
	return out, nil
}

// githubRange turns ">= 1.0, < 1.2.3" into range events, or "= 1.0" into an
// exact version. A range it cannot read covers every version: better to report
// than to miss.
func githubRange(expr string) ([][]bounds, []string) {
	everything := [][]bounds{{{Introduced: "0"}}}
	events, lower := []bounds{}, false
	for part := range strings.SplitSeq(expr, ",") {
		op, v, _ := strings.Cut(strings.TrimSpace(part), " ")
		v = strings.TrimPrefix(strings.TrimSpace(v), "v")
		if _, ok := canonical(v); !ok {
			return everything, nil
		}
		switch op {
		case "=":
			return nil, []string{v}
		case ">=", ">":
			events, lower = append(events, bounds{Introduced: v}), true
		case "<":
			events = append(events, bounds{Fixed: v})
		case "<=":
			events = append(events, bounds{LastAffected: v})
		default:
			return everything, nil
		}
	}
	if !lower {
		events = append(events, bounds{Introduced: "0"})
	}
	return [][]bounds{events}, nil
}
