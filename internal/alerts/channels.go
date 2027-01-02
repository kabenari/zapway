package alerts

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// The channel types an admin can add.
const (
	TypeSlack     = "slack"
	TypeEmail     = "email"
	TypePagerDuty = "pagerduty"
	TypeTeams     = "teams"
	TypeWebhook   = "webhook"
)

// The names of the sealed secrets of a channel.
const (
	secretURL      = "url"
	secretRouting  = "routing_key"
	secretPassword = "password"
	secretSigning  = "signing_secret"
)

const (
	maxNameLen    = 120
	maxURLLen     = 2048
	maxSecretLen  = 1024
	maxRecipients = 20
	regionUS      = "us"
	regionEU      = "eu"
	signingPrefix = "whsec_"
)

// ChannelConfig is the part of a channel that is not secret.
type ChannelConfig struct {
	Host     string   `json:"host,omitempty"`     // slack, teams, webhook
	Region   string   `json:"region,omitempty"`   // pagerduty: us or eu
	Address  string   `json:"address,omitempty"`  // email: host:port
	Username string   `json:"username,omitempty"` // email
	From     string   `json:"from,omitempty"`     // email
	To       []string `json:"to,omitempty"`       // email
}

// Change is what an admin sends to make or change a channel. A nil field is
// left as it is.
type Change struct {
	Name    *string   `json:"name"`
	Kinds   *[]string `json:"kinds"`
	TeamIDs *[]string `json:"team_ids"`
	Enabled *bool     `json:"enabled"`

	URL        *secrets.Secret `json:"url"`
	Region     *string         `json:"region"`
	RoutingKey *secrets.Secret `json:"routing_key"`
	Address    *string         `json:"address"`
	Username   *string         `json:"username"`
	Password   *secrets.Secret `json:"password"`
	From       *string         `json:"from"`
	To         *[]string       `json:"to"`
}

// InputError says what is wrong with a Change, in words for the admin. It never
// repeats a value.
type InputError struct{ Msg string }

func (e *InputError) Error() string { return e.Msg }

func invalid(msg string) error { return &InputError{msg} }

// ErrNoMasterKey means secrets cannot be stored.
var ErrNoMasterKey = errors.New("no master key")

// SecretLabel binds a channel's sealed secrets to it.
func SecretLabel(id string) string { return "alert_channel:" + id }

// Config is the stored settings of a channel that are not secret.
func Config(c store.AlertChannel) ChannelConfig {
	var out ChannelConfig
	_ = json.Unmarshal([]byte(c.Config), &out) // written by Apply
	return out
}

func (h *Hub) openSecrets(c store.AlertChannel) (map[string]string, error) {
	out := map[string]string{}
	if c.Secret == "" {
		return out, nil
	}
	if h.o.Cipher == nil {
		return nil, errSecret
	}
	plain, err := h.o.Cipher.Open(c.Secret, SecretLabel(c.ID))
	if err != nil {
		return nil, errSecret
	}
	if err := json.Unmarshal(plain, &out); err != nil {
		return nil, errSecret
	}
	return out, nil
}

// SecretsSet names the secrets a channel has, never their values.
func (h *Hub) SecretsSet(c store.AlertChannel) []string {
	sec, err := h.openSecrets(c)
	out := []string{}
	if err != nil {
		return out
	}
	for k := range sec {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func newSigningSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails
	return signingPrefix + base64.StdEncoding.EncodeToString(b)
}

// Apply checks ch and returns c changed by it, with its secrets sealed. c has
// its ID, OrgID and Type set; a new one has no Config. The second result is the
// signing secret to show once, when one was made: for a new webhook channel,
// when its host changes, and when rotate asks for it.
func (h *Hub) Apply(c store.AlertChannel, ch Change, rotate bool) (store.AlertChannel, string, error) {
	var none store.AlertChannel
	if h.o.Cipher == nil {
		return none, "", ErrNoMasterKey
	}
	create := c.Config == ""
	sec, err := h.openSecrets(c)
	if err != nil {
		return none, "", invalid("the stored secrets cannot be read with this master key; delete the channel and add it again")
	}
	cfg := Config(c)

	if ch.Name != nil {
		c.Name = strings.TrimSpace(*ch.Name)
	}
	if n := utf8.RuneCountInString(c.Name); n < 1 || n > maxNameLen || strings.IndexFunc(c.Name, unicode.IsControl) >= 0 {
		return none, "", invalid("name must be 1 to 120 characters without control characters")
	}
	if ch.Enabled != nil {
		c.Enabled = *ch.Enabled
	}
	if ch.TeamIDs != nil {
		c.TeamIDs = unique(*ch.TeamIDs)
	}
	if ch.Kinds != nil {
		c.Kinds = unique(*ch.Kinds)
	}
	if err := checkKinds(c.Type, c.Kinds); err != nil {
		return none, "", err
	}
	value := func(p *secrets.Secret) string {
		if p == nil {
			return ""
		}
		return strings.TrimSpace(p.Reveal())
	}
	for _, v := range []string{value(ch.RoutingKey), value(ch.Password)} {
		if len(v) > maxSecretLen {
			return none, "", invalid("a secret may be at most 1024 characters")
		}
	}

	show := ""
	switch c.Type {
	case TypeSlack, TypeTeams, TypeWebhook:
		old := cfg.Host
		if raw := value(ch.URL); raw != "" {
			host, err := h.checkURL(raw)
			if err != nil {
				return none, "", err
			}
			cfg.Host, sec[secretURL] = host, raw
		}
		if sec[secretURL] == "" {
			return none, "", invalid("enter the web address to send to")
		}
		// A signing secret is never used with a host it was not shown for.
		if c.Type == TypeWebhook && (sec[secretSigning] == "" || old != cfg.Host || rotate) {
			show = newSigningSecret()
			sec[secretSigning] = show
		}
	case TypePagerDuty:
		old := cfg.Region
		if ch.Region != nil {
			cfg.Region = *ch.Region
		}
		if cfg.Region == "" {
			cfg.Region = regionUS
		}
		if cfg.Region != regionUS && cfg.Region != regionEU {
			return none, "", invalid("region must be us or eu")
		}
		key := value(ch.RoutingKey)
		if key == "" && !create && old != cfg.Region {
			return none, "", invalid("type the routing key again to change the region")
		}
		if key != "" {
			sec[secretRouting] = key
		}
		if sec[secretRouting] == "" {
			return none, "", invalid("enter the routing key")
		}
	case TypeEmail:
		if err := h.applyEmail(&cfg, sec, ch, value(ch.Password)); err != nil {
			return none, "", err
		}
	default:
		return none, "", invalid("type must be slack, email, pagerduty, teams or webhook")
	}
	if rotate && c.Type != TypeWebhook {
		return none, "", invalid("only a webhook channel has a signing secret")
	}

	text, err := json.Marshal(cfg)
	if err != nil {
		return none, "", err
	}
	c.Config, c.Secret = string(text), ""
	if len(sec) > 0 {
		plain, err := json.Marshal(sec)
		if err != nil {
			return none, "", err
		}
		if c.Secret, err = h.o.Cipher.Seal(plain, SecretLabel(c.ID)); err != nil {
			return none, "", err
		}
	}
	return c, show, nil
}

func (h *Hub) applyEmail(cfg *ChannelConfig, sec map[string]string, ch Change, password string) error {
	old := cfg.Address
	set := func(dst *string, src *string) {
		if src != nil {
			*dst = strings.TrimSpace(*src)
		}
	}
	set(&cfg.Address, ch.Address)
	set(&cfg.Username, ch.Username)
	set(&cfg.From, ch.From)
	if ch.To != nil {
		cfg.To = *ch.To
	}
	cfg.Address = strings.ToLower(cfg.Address)
	host, port, err := net.SplitHostPort(cfg.Address)
	if err != nil || host == "" || port == "" {
		return invalid("enter the mail server as host:port")
	}
	if err := h.o.Guard.CheckHost(host); err != nil {
		return invalid("address not allowed")
	}
	if _, err := mail.ParseAddress(cfg.From); err != nil {
		return invalid("from must be one email address")
	}
	if len(cfg.To) == 0 || len(cfg.To) > maxRecipients {
		return invalid("to must list 1 to 20 email addresses")
	}
	for _, to := range cfg.To {
		if _, err := mail.ParseAddress(to); err != nil {
			return invalid("to must list 1 to 20 email addresses")
		}
	}
	if cfg.Username == "" {
		if password != "" {
			return invalid("enter the user name the password belongs to")
		}
		delete(sec, secretPassword)
		return nil
	}
	if password != "" {
		sec[secretPassword] = password
		return nil
	}
	if sec[secretPassword] == "" {
		return invalid("enter the password")
	}
	if old != "" && old != cfg.Address {
		return invalid("type the password again to change the mail server")
	}
	return nil
}

// checkURL checks an address messages are posted to and returns its host.
func (h *Hub) checkURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxURLLen || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", invalid("enter a web address starting with https, without a user name or password in it")
	}
	if u.Scheme == "http" && !h.o.Guard.Listed(u.Hostname()) {
		return "", invalid("the address must start with https, unless the server allows the host")
	}
	if err := h.o.Guard.CheckHost(u.Hostname()); err != nil {
		return "", invalid("address not allowed")
	}
	return strings.ToLower(u.Host), nil
}

func checkKinds(typ string, kinds []string) error {
	if len(kinds) == 0 {
		return invalid("choose at least one alert")
	}
	for _, k := range kinds {
		if !slices.Contains(Kinds, k) {
			return invalid("unknown alert kind")
		}
		if typ == TypePagerDuty && !slices.Contains(endingKinds, k) {
			return invalid(fmt.Sprintf("PagerDuty takes only alerts that end: %s", strings.Join(endingKinds, ", ")))
		}
	}
	return nil
}

// unique sorts s and drops repeats and empty strings.
func unique(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return slices.DeleteFunc(slices.Compact(out), func(v string) bool { return v == "" })
}
