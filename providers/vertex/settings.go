package vertex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/zapway/zapway/pkg/provider"
)

// Auth mode ids, as in manifest.yaml.
const (
	modeKey           = "service_account_key"
	modeADC           = "adc"
	modeImpersonation = "impersonation"
)

const defaultAPIVersion = "v1"

var (
	projectPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	regionPattern  = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	targetPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+\.gserviceaccount\.com$`)
)

// settings are the effective non-secret settings of one provider instance.
type settings struct {
	ProjectID     string
	Region        string
	APIVersion    string
	TargetAccount string
}

// parseSettings decodes raw strictly against the non-secret fields of mode.
// Every key must name such a field, so a secret field name in settings is
// rejected. Any violation wraps provider.ErrInvalidConfig.
func parseSettings(mode provider.AuthMode, raw json.RawMessage) (settings, error) {
	s := settings{APIVersion: defaultAPIVersion}
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		var kv map[string]json.RawMessage
		if err := json.Unmarshal(raw, &kv); err != nil {
			return s, fmt.Errorf("init: settings must be a JSON object: %w", provider.ErrInvalidConfig)
		}
		for key, val := range kv {
			if !slices.ContainsFunc(mode.Fields, func(f provider.Field) bool { return f.Name == key && !f.Secret }) {
				return s, fmt.Errorf("init: unknown setting %q for auth mode %q: %w", key, mode.ID, provider.ErrInvalidConfig)
			}
			var str string
			if err := json.Unmarshal(val, &str); err != nil {
				return s, fmt.Errorf("init: setting %q must be a string: %w", key, provider.ErrInvalidConfig)
			}
			str = strings.TrimSpace(str)
			switch key {
			case "project_id":
				s.ProjectID = str
			case "region":
				s.Region = str
			case "api_version":
				if str != "" {
					s.APIVersion = str
				}
			case "target_service_account":
				s.TargetAccount = str
			}
		}
	}
	if !projectPattern.MatchString(s.ProjectID) {
		return s, fmt.Errorf("init: setting \"project_id\" must be a Google Cloud project id: %w", provider.ErrInvalidConfig)
	}
	if s.Region != "global" && !regionPattern.MatchString(s.Region) {
		return s, fmt.Errorf("init: setting \"region\" must be a Google Cloud region such as us-central1, or global: %w", provider.ErrInvalidConfig)
	}
	if s.APIVersion != "v1" && s.APIVersion != "v1beta1" {
		return s, fmt.Errorf("init: setting \"api_version\" must be v1 or v1beta1: %w", provider.ErrInvalidConfig)
	}
	if mode.ID == modeImpersonation && !targetPattern.MatchString(s.TargetAccount) {
		return s, fmt.Errorf("init: setting \"target_service_account\" must be a service account email: %w", provider.ErrInvalidConfig)
	}
	return s, nil
}

// defaultHost returns the Vertex AI host for a region.
func defaultHost(region string) string {
	if region == "global" {
		return "https://aiplatform.googleapis.com"
	}
	return "https://" + region + "-aiplatform.googleapis.com"
}

// checkBaseURL accepts https, or http on a loopback host only, so a bearer
// token never travels in clear text to a remote host.
func checkBaseURL(base string) (*url.URL, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("init: base_url must be an absolute URL without credentials, query or fragment: %w", provider.ErrInvalidConfig)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return nil, fmt.Errorf("init: base_url must use https unless the host is loopback: %w", provider.ErrInvalidConfig)
		}
	default:
		return nil, fmt.Errorf("init: base_url must use https: %w", provider.ErrInvalidConfig)
	}
	return u, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}
