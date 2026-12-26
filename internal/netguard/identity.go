package netguard

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

// EnvIdentityHosts names the setting that allows extra hosts to receive cloud
// identity tokens, for messages.
const EnvIdentityHosts = "GW_ALLOWED_IDENTITY_HOSTS"

// identityModes are the auth modes whose tokens come from the gateway's own
// cloud identity. No stored secret is re-entered when their address changes, so
// the address itself is restricted.
var identityModes = map[string]map[string]func(host string) bool{
	"azure-openai":  {"entra_managed_identity": azureHost},
	"azure-foundry": {"entra_managed_identity": azureHost},
	"vertex":        {"adc": googleHost, "impersonation": googleHost},
	"bedrock":       {"iam_role": bedrockHost, "assume_role": bedrockHost},
}

// azureHost lists only the Azure AI service domains. Others, such as
// azure-api.net or inference.ml.azure.com, can run a customer's code.
func azureHost(h string) bool {
	for _, service := range []string{"openai", "cognitiveservices", "services.ai"} {
		for _, tld := range []string{"com", "us", "cn"} {
			if strings.HasSuffix(h, "."+service+".azure."+tld) {
				return true
			}
		}
	}
	return false
}

func googleHost(h string) bool { return strings.HasSuffix(h, ".googleapis.com") }

// bedrockPattern is narrow because customers can serve their own content under
// amazonaws.com (load balancers, API Gateway, EC2).
var bedrockPattern = regexp.MustCompile(`^(vpce-[a-z0-9-]+\.)?bedrock-runtime(-fips)?\.[a-z0-9-]+(\.vpce)?\.(amazonaws\.com(\.cn)?|api\.aws)$`)

func bedrockHost(h string) bool { return bedrockPattern.MatchString(h) }

var hostChars = regexp.MustCompile(`^[a-z0-9.-]+$`)

// AllowIdentityHosts lets the named hosts (exact names or IP addresses) receive
// cloud identity tokens. Call it only while building the Guard.
func (g *Guard) AllowIdentityHosts(hosts ...string) error {
	for _, h := range hosts {
		h = normalise(h)
		if h == "" {
			continue
		}
		if _, err := netip.ParseAddr(h); err != nil && !hostChars.MatchString(h) {
			return fmt.Errorf("identity host %q: want a host name or IP, without scheme, port or wildcard", h)
		}
		if g.identity == nil {
			g.identity = map[string]bool{}
		}
		g.identity[h] = true
	}
	return nil
}

// CheckIdentity refuses a base URL that would receive a cloud identity token
// without being the vendor's own HTTPS domain or a host the operator listed.
// authMode is the resolved mode id. An empty baseURL means the adapter's
// vendor default, and modes with a stored secret always pass.
func (g *Guard) CheckIdentity(providerType, authMode, baseURL string) error {
	vendor := identityModes[providerType][authMode]
	if vendor == nil || baseURL == "" {
		return nil
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return fmt.Errorf("%w: unreadable base URL", ErrBlocked)
	}
	h := normalise(u.Hostname())
	if g.identity[h] || (u.Scheme == "https" && hostChars.MatchString(h) && vendor(h)) {
		return nil
	}
	return refuse(u.Hostname(), "this auth mode sends the gateway's cloud identity, so the address must be the vendor's own HTTPS domain or be listed in "+EnvIdentityHosts)
}
