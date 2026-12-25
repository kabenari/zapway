package bedrock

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

const defaultSessionName = "zapway"

var (
	// regionPattern accepts commercial regions (us-east-1), gov (us-gov-west-1)
	// and China (cn-north-1) region names.
	regionPattern  = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d$`)
	roleARNPattern = regexp.MustCompile(`^arn:aws[a-z-]*:iam::\d{12}:role/.+$`)
	sessionPattern = regexp.MustCompile(`^[\w+=,.@-]{2,64}$`)
)

// settings are the effective non-secret settings of one provider instance.
type settings struct {
	Region      string
	RoleARN     string
	ExternalID  string
	SessionName string
}

// parseSettings decodes raw strictly against the non-secret fields of mode.
// Every key must name such a field. Any violation wraps provider.ErrInvalidConfig.
func parseSettings(mode provider.AuthMode, raw json.RawMessage) (settings, error) {
	s := settings{SessionName: defaultSessionName}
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
			case "region":
				s.Region = str
			case "role_arn":
				s.RoleARN = str
			case "external_id":
				s.ExternalID = str
			case "session_name":
				if str != "" {
					s.SessionName = str
				}
			}
		}
	}
	if !regionPattern.MatchString(s.Region) {
		return s, fmt.Errorf("init: setting \"region\" must be an AWS region such as us-east-1: %w", provider.ErrInvalidConfig)
	}
	if mode.ID == "assume_role" {
		if !roleARNPattern.MatchString(s.RoleARN) {
			return s, fmt.Errorf("init: setting \"role_arn\" must be an IAM role ARN: %w", provider.ErrInvalidConfig)
		}
		if !sessionPattern.MatchString(s.SessionName) {
			return s, fmt.Errorf("init: setting \"session_name\" must be 2-64 characters of letters, digits and +=,.@_-: %w", provider.ErrInvalidConfig)
		}
	}
	return s, nil
}

// checkBaseURL applies the rule that a signed request never travels in clear
// text to a remote host: https, or http for a loopback host only.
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
