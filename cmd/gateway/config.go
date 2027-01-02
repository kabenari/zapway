package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/clientaddr"
	"github.com/zapway/zapway/internal/jobs"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/requestlog"
	"github.com/zapway/zapway/internal/secrets"
)

const (
	defaultDataAddr = ":8080"
	// The admin plane is loopback unless the operator says otherwise; the
	// image sets GW_ADMIN_ADDR so that its published port works.
	defaultAdminAddr       = "127.0.0.1:8081"
	defaultLogLevel        = "info"
	defaultLogFormat       = "json"
	defaultShutdownTimeout = 30 * time.Second
	defaultRequestTimeout  = 30 * time.Second
	defaultMaxBodyBytes    = 20 << 20
	defaultBodyReadTimeout = 60 * time.Second
	// defaultDBPath is relative to the working directory; /data/ is gitignored.
	// Containers set GW_DB_PATH explicitly.
	defaultDBPath = "data/zapway.db"
	// defaultUsageQueueSize and minUsageQueueSize bound the usage event queue.
	defaultUsageQueueSize = 8192
	minUsageQueueSize     = 16
	maxLogRetentionDays   = 365
	maxJobRetentionHours  = 7 * 24
)

// config is the process configuration. Precedence is flag over environment
// over built-in default.
type config struct {
	DataAddr        string        // -data-addr,        GW_DATA_ADDR,        default ":8080"
	AdminAddr       string        // -admin-addr,       GW_ADMIN_ADDR,       default "127.0.0.1:8081"
	LogLevel        slog.Level    // -log-level,        GW_LOG_LEVEL,        debug|info|warn|error, default info
	LogFormat       string        // -log-format,       GW_LOG_FORMAT,       json|text, default json
	ShutdownTimeout time.Duration // -shutdown-timeout, GW_SHUTDOWN_TIMEOUT, default 30s
	DBPath          string        // -db-path,          GW_DB_PATH,          SQLite file, default "data/zapway.db"
	RequestTimeout  time.Duration // -request-timeout,  GW_REQUEST_TIMEOUT,  default 30s, must be > 0
	MaxBodyBytes    int64         // -max-body-bytes,   GW_MAX_BODY_BYTES,   default 20971520, must be > 0
	BodyReadTimeout time.Duration // -body-read-timeout, GW_BODY_READ_TIMEOUT, default 60s, must be > 0
	PublicURL       string        // -public-url,       GW_PUBLIC_URL,       data-plane URL clients use; "" = unknown
	UsageQueueSize  int           // -usage-queue-size, GW_USAGE_QUEUE_SIZE, default 8192, must be >= 16
	// DatabaseURL selects the Postgres config store; DBPath then holds no
	// data. Read from GW_DATABASE_URL only: it carries a password, and flags
	// show in ps. The zero value means SQLite.
	DatabaseURL secrets.Secret
	// LogDatabaseURL selects the Postgres request-log database
	// (GW_LOG_DATABASE_URL); DatabaseURL when unset, no sink when both are.
	LogDatabaseURL secrets.Secret
	// LogRetention is GW_LOG_RETENTION_DAYS, default 7 days.
	LogRetention time.Duration
	// JobRetention is GW_JOB_RETENTION_HOURS: how long an async job and its
	// reply are kept, default 24 hours.
	JobRetention time.Duration
	// PricingOverride is the operator price override file (-pricing-override,
	// GW_PRICING_OVERRIDE). Empty means pricing.override.yaml beside DBPath;
	// see pricingOverridePath.
	PricingOverride string
	// MasterKey is read from GW_MASTER_KEY only. There is deliberately no flag:
	// flags show in ps and shell history. The zero value means "not set".
	MasterKey secrets.MasterKey
	// PreviousMasterKey (GW_MASTER_KEY_PREVIOUS) only decrypts, during a rotation.
	PreviousMasterKey secrets.MasterKey
	// Reencrypt rewrites every credential under MasterKey and exits.
	Reencrypt bool
	// AdminEmail and AdminPassword create the first admin on first start. The
	// password is read from GW_ADMIN_PASSWORD only (flags show in ps) and is a
	// secrets.Secret, so formatting a config prints [redacted]. Both are zero
	// when no bootstrap was asked for.
	AdminEmail    string         // -admin-email, GW_ADMIN_EMAIL; trimmed, lower-cased
	AdminPassword secrets.Secret // GW_ADMIN_PASSWORD
	SessionTTL    time.Duration  // -session-ttl, GW_SESSION_TTL, default 12h, in (0, 30d]
	// MetricsToken, when set, is required as a bearer token on /metrics.
	// GW_METRICS_TOKEN only, like the other secrets.
	MetricsToken secrets.Secret
	// Tracing is true when the OTEL_* variables turn OTLP trace export on.
	Tracing bool
	// Healthcheck is set by -healthcheck only; there is deliberately no
	// environment variable, so a service environment can never turn the server
	// into a probe.
	Healthcheck bool
	// Guard allows the private and loopback provider hosts named in
	// -allowed-private-hosts, GW_ALLOWED_PRIVATE_HOSTS (comma separated host
	// names, IPs or CIDRs). Nil allows none.
	Guard *netguard.Guard
	// SecurityChecksOff stops the background checks: -security-checks,
	// GW_SECURITY_CHECKS, on|off, default on.
	SecurityChecksOff bool
	// ModelWatchOff stops the model watch: -model-watch, GW_MODEL_WATCH,
	// on|off, default on.
	ModelWatchOff bool
	// AdminURL is -admin-url, GW_ADMIN_URL: the address people use for the
	// admin UI. Reset links are built from it; "" turns them off.
	AdminURL string
	// TrustedProxies is -trusted-proxies, GW_TRUSTED_PROXIES: the proxies whose
	// forwarding headers count. Nil trusts none.
	TrustedProxies *clientaddr.Proxies
	// RecoverAdmin is -recover-admin: the e-mail of a locked-out user to let
	// back in, then exit.
	RecoverAdmin string
	// SecurityChecksSet, ModelWatchSet and LogRetentionSet say the server gave
	// the value, which the admin UI then cannot change.
	SecurityChecksSet bool
	ModelWatchSet     bool
	LogRetentionSet   bool
	// Alerts are the budget alert channels, from the GW_ALERT_* environment
	// variables only: they carry tokens and a password. Nil means no alerts. A
	// pointer keeps config comparable.
	Alerts *alertChannels
}

const (
	defaultSessionTTL = 12 * time.Hour
	maxSessionTTL     = 30 * 24 * time.Hour
)

// alertChannels are the configured alert senders.
type alertChannels struct{ senders []alerts.Sender }

// usageError marks an error that the flag package has already reported to the
// user (with usage text), so callers must not print it a second time.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

// parseConfig resolves flags over environment over defaults. -version sets
// showVersion. -h/--help returns flag.ErrHelp after printing usage to stderr.
func parseConfig(args []string, getenv func(string) string, stderr io.Writer) (cfg config, showVersion bool, err error) {
	envOr := func(key, def string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return def
	}

	timeout := defaultShutdownTimeout
	if v := getenv("GW_SHUTDOWN_TIMEOUT"); v != "" {
		timeout, err = time.ParseDuration(v)
		if err != nil {
			return config{}, false, fmt.Errorf("GW_SHUTDOWN_TIMEOUT: %w", err)
		}
	}

	reqTimeout := defaultRequestTimeout
	if v := getenv("GW_REQUEST_TIMEOUT"); v != "" {
		reqTimeout, err = time.ParseDuration(v)
		if err != nil {
			return config{}, false, fmt.Errorf("GW_REQUEST_TIMEOUT: %w", err)
		}
	}
	bodyTimeout := defaultBodyReadTimeout
	if v := getenv("GW_BODY_READ_TIMEOUT"); v != "" {
		bodyTimeout, err = time.ParseDuration(v)
		if err != nil {
			return config{}, false, fmt.Errorf("GW_BODY_READ_TIMEOUT: %w", err)
		}
	}
	maxBody := int64(defaultMaxBodyBytes)
	if v := getenv("GW_MAX_BODY_BYTES"); v != "" {
		maxBody, err = strconv.ParseInt(v, 10, 64)
		if err != nil {
			return config{}, false, fmt.Errorf("GW_MAX_BODY_BYTES: %w", err)
		}
	}

	usageQueue := defaultUsageQueueSize
	if v := getenv("GW_USAGE_QUEUE_SIZE"); v != "" {
		usageQueue, err = strconv.Atoi(v)
		if err != nil {
			return config{}, false, fmt.Errorf("GW_USAGE_QUEUE_SIZE: %w", err)
		}
	}

	var level, allowedHosts, identityHosts, checks, watch, proxies string
	fs := flag.NewFlagSet("gateway", flag.ContinueOnError)
	var adminEmail string
	fs.StringVar(&adminEmail, "admin-email", getenv("GW_ADMIN_EMAIL"), "email of the first admin, created on first start with GW_ADMIN_PASSWORD (env GW_ADMIN_EMAIL)")
	sessionTTL := defaultSessionTTL
	if v := getenv("GW_SESSION_TTL"); v != "" {
		sessionTTL, err = time.ParseDuration(v)
		if err != nil {
			return config{}, false, fmt.Errorf("GW_SESSION_TTL: %w", err)
		}
	}
	fs.StringVar(&allowedHosts, "allowed-private-hosts", getenv(netguard.EnvAllowedHosts), "private or loopback provider hosts to allow, comma separated names, IPs or CIDRs (env GW_ALLOWED_PRIVATE_HOSTS)")
	fs.StringVar(&identityHosts, "allowed-identity-hosts", getenv(netguard.EnvIdentityHosts), "hosts besides the cloud vendor's that may receive managed identity, ADC or IAM role tokens, comma separated (env GW_ALLOWED_IDENTITY_HOSTS)")
	fs.DurationVar(&cfg.SessionTTL, "session-ttl", sessionTTL, "admin session lifetime, up to 30d (env GW_SESSION_TTL)")
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.DataAddr, "data-addr", envOr("GW_DATA_ADDR", defaultDataAddr), "data-plane listen address (env GW_DATA_ADDR)")
	fs.StringVar(&cfg.AdminAddr, "admin-addr", envOr("GW_ADMIN_ADDR", defaultAdminAddr), "admin-plane listen address (env GW_ADMIN_ADDR)")
	fs.StringVar(&level, "log-level", envOr("GW_LOG_LEVEL", defaultLogLevel), "log level: debug, info, warn or error (env GW_LOG_LEVEL)")
	fs.StringVar(&cfg.LogFormat, "log-format", envOr("GW_LOG_FORMAT", defaultLogFormat), "log format: json or text (env GW_LOG_FORMAT)")
	fs.DurationVar(&cfg.ShutdownTimeout, "shutdown-timeout", timeout, "graceful shutdown deadline (env GW_SHUTDOWN_TIMEOUT)")
	fs.StringVar(&cfg.DBPath, "db-path", envOr("GW_DB_PATH", defaultDBPath), "SQLite database file, unused when GW_DATABASE_URL selects Postgres (env GW_DB_PATH)")
	fs.DurationVar(&cfg.RequestTimeout, "request-timeout", reqTimeout, "upstream request timeout; on streams, time to first frame (env GW_REQUEST_TIMEOUT)")
	fs.DurationVar(&cfg.BodyReadTimeout, "body-read-timeout", bodyTimeout, "time a data-plane request body may take to arrive (env GW_BODY_READ_TIMEOUT)")
	fs.Int64Var(&cfg.MaxBodyBytes, "max-body-bytes", maxBody, "maximum request body size in bytes (env GW_MAX_BODY_BYTES)")
	fs.IntVar(&cfg.UsageQueueSize, "usage-queue-size", usageQueue, "usage event queue capacity; when full, bodies are dropped first and counters are kept (env GW_USAGE_QUEUE_SIZE)")
	fs.StringVar(&cfg.PublicURL, "public-url", getenv("GW_PUBLIC_URL"), "URL clients use to reach the data plane, shown in playground code snippets; https also marks the admin session cookie Secure (env GW_PUBLIC_URL)")
	fs.StringVar(&cfg.PricingOverride, "pricing-override", getenv("GW_PRICING_OVERRIDE"), "operator price override file; default pricing.override.yaml beside -db-path (env GW_PRICING_OVERRIDE)")
	fs.StringVar(&checks, "security-checks", envOr("GW_SECURITY_CHECKS", "on"), "background checks for unusual usage and unsafe settings: on or off (env GW_SECURITY_CHECKS)")
	fs.StringVar(&watch, "model-watch", envOr("GW_MODEL_WATCH", "on"), "background checks for removed, retiring and duplicate models, which list each provider's models daily: on or off (env GW_MODEL_WATCH)")
	fs.StringVar(&cfg.AdminURL, "admin-url", getenv("GW_ADMIN_URL"), "URL people use to reach the admin UI, used in password reset links; https also sends HSTS (env GW_ADMIN_URL)")
	fs.StringVar(&proxies, "trusted-proxies", getenv("GW_TRUSTED_PROXIES"), "reverse proxies whose X-Forwarded-For and X-Forwarded-Proto count, comma separated IPs or CIDRs (env GW_TRUSTED_PROXIES)")
	fs.StringVar(&cfg.RecoverAdmin, "recover-admin", "", "give the user with this e-mail a new password, remove their two-step login, make them an enabled admin, then exit")
	fs.BoolVar(&showVersion, "version", false, "print version and exit")
	fs.BoolVar(&cfg.Healthcheck, "healthcheck", false, "probe /readyz on the data plane and exit 0 or 1; for container healthchecks")

	fs.BoolVar(&cfg.Reencrypt, "reencrypt-credentials", false, "re-encrypt every provider credential under GW_MASTER_KEY, then exit; for master key rotation")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return config{}, false, err
		}
		return config{}, false, usageError{err}
	}
	if showVersion {
		return cfg, true, nil
	}

	// Nil, which allows no private host, unless the operator named some.
	if strings.TrimSpace(allowedHosts+identityHosts) != "" {
		cfg.Guard, err = netguard.New(strings.Split(allowedHosts, ",")...)
		if err != nil {
			return config{}, false, fmt.Errorf("GW_ALLOWED_PRIVATE_HOSTS: %w", err)
		}
		if err := cfg.Guard.AllowIdentityHosts(strings.Split(identityHosts, ",")...); err != nil {
			return config{}, false, fmt.Errorf("GW_ALLOWED_IDENTITY_HOSTS: %w", err)
		}
	}
	if cfg.TrustedProxies, err = clientaddr.Parse(proxies); err != nil {
		return config{}, false, fmt.Errorf("GW_TRUSTED_PROXIES: %w", err)
	}
	senders, err := alerts.FromEnv(getenv, cfg.Guard)
	if err != nil {
		return config{}, false, err
	}
	if len(senders) > 0 {
		cfg.Alerts = &alertChannels{senders}
	}
	cfg.SecurityChecksSet = getenv("GW_SECURITY_CHECKS") != ""
	cfg.ModelWatchSet = getenv("GW_MODEL_WATCH") != ""
	cfg.LogRetentionSet = getenv("GW_LOG_RETENTION_DAYS") != ""
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "security-checks":
			cfg.SecurityChecksSet = true
		case "model-watch":
			cfg.ModelWatchSet = true
		}
	})
	switch checks {
	case "on":
	case "off":
		cfg.SecurityChecksOff = true
	default:
		return config{}, false, fmt.Errorf("invalid security-checks %q: want on or off", checks)
	}
	switch watch {
	case "on":
	case "off":
		cfg.ModelWatchOff = true
	default:
		return config{}, false, fmt.Errorf("invalid model-watch %q: want on or off", watch)
	}
	cfg.LogLevel, err = parseLevel(level)
	if err != nil {
		return config{}, false, err
	}
	// Unset is allowed (nothing consumes the key yet); set but malformed is a
	// hard error so a typo is never silently ignored. The error never contains
	// the value.
	if v := getenv("GW_MASTER_KEY"); strings.TrimSpace(v) != "" {
		cfg.MasterKey, err = secrets.ParseMasterKey(v)
		if err != nil {
			return config{}, false, fmt.Errorf("GW_MASTER_KEY: %w", err)
		}
	}
	if v := getenv("GW_MASTER_KEY_PREVIOUS"); strings.TrimSpace(v) != "" {
		cfg.PreviousMasterKey, err = secrets.ParseMasterKey(v)
		switch {
		case err != nil:
			return config{}, false, fmt.Errorf("GW_MASTER_KEY_PREVIOUS: %w", err)
		case !cfg.MasterKey.IsSet():
			return config{}, false, errors.New("GW_MASTER_KEY_PREVIOUS is set without GW_MASTER_KEY")
		case cfg.PreviousMasterKey == cfg.MasterKey:
			return config{}, false, errors.New("GW_MASTER_KEY_PREVIOUS is the same as GW_MASTER_KEY")
		}
	}
	if err := cfg.parseAdmin(adminEmail, getenv("GW_ADMIN_PASSWORD")); err != nil {
		return config{}, false, err
	}
	cfg.MetricsToken = secrets.NewSecret(getenv("GW_METRICS_TOKEN"))
	if v := strings.TrimSpace(getenv("GW_DATABASE_URL")); v != "" {
		cfg.DatabaseURL = secrets.NewSecret(v)
	}
	cfg.LogDatabaseURL = cfg.DatabaseURL
	if v := strings.TrimSpace(getenv("GW_LOG_DATABASE_URL")); v != "" {
		cfg.LogDatabaseURL = secrets.NewSecret(v)
	}
	cfg.JobRetention = jobs.DefaultRetention
	if v := getenv("GW_JOB_RETENTION_HOURS"); v != "" {
		hours, err := strconv.Atoi(v)
		if err != nil || hours < 1 || hours > maxJobRetentionHours {
			return config{}, false, fmt.Errorf("GW_JOB_RETENTION_HOURS: want a whole number from 1 to %d", maxJobRetentionHours)
		}
		cfg.JobRetention = time.Duration(hours) * time.Hour
	}
	cfg.LogRetention = requestlog.DefaultRetention
	if v := getenv("GW_LOG_RETENTION_DAYS"); v != "" {
		days, err := strconv.Atoi(v)
		if err != nil || days < 1 || days > maxLogRetentionDays {
			return config{}, false, fmt.Errorf("GW_LOG_RETENTION_DAYS: want a whole number from 1 to %d", maxLogRetentionDays)
		}
		cfg.LogRetention = time.Duration(days) * 24 * time.Hour
	}
	if cfg.Tracing, err = parseOTEL(getenv); err != nil {
		return config{}, false, err
	}
	if err := cfg.validate(); err != nil {
		return config{}, false, err
	}
	return cfg, false, nil
}

// parseAdmin validates the bootstrap credentials. Setting only one of email
// and password is an error. Errors never contain the password.
func (c *config) parseAdmin(email, password string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	hasEmail, hasPassword := email != "", password != ""
	switch {
	case !hasEmail && !hasPassword:
		return nil
	case hasEmail != hasPassword:
		return errors.New("GW_ADMIN_EMAIL and GW_ADMIN_PASSWORD must be set together")
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || !strings.Contains(email, "@") {
		return errors.New("GW_ADMIN_EMAIL: not a valid email address")
	}
	pw := secrets.NewSecret(password)
	if err := auth.ValidatePassword(pw); err != nil {
		return fmt.Errorf("GW_ADMIN_PASSWORD: %w", err)
	}
	c.AdminEmail, c.AdminPassword = email, pw
	return nil
}

func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("invalid log level %q: want debug, info, warn or error", s)
}

// validate checks addresses (host:port, numeric port 0-65535), the log format,
// ShutdownTimeout > 0 and a non-empty DBPath. It rejects identical,
// non-zero-port Data and Admin addresses.
func (c config) validate() error {
	dataPort, err := checkAddr("data-addr", c.DataAddr)
	if err != nil {
		return err
	}
	if _, err := checkAddr("admin-addr", c.AdminAddr); err != nil {
		return err
	}
	if c.DataAddr == c.AdminAddr && dataPort != 0 {
		return fmt.Errorf("data-addr and admin-addr are both %q: the planes need separate listeners", c.DataAddr)
	}
	if c.LogFormat != "json" && c.LogFormat != "text" {
		return fmt.Errorf("invalid log format %q: want json or text", c.LogFormat)
	}
	if c.ShutdownTimeout <= 0 {
		return fmt.Errorf("shutdown-timeout must be positive, got %s", c.ShutdownTimeout)
	}
	if c.RequestTimeout <= 0 {
		return fmt.Errorf("request-timeout must be positive, got %s", c.RequestTimeout)
	}
	if c.BodyReadTimeout <= 0 {
		return fmt.Errorf("body-read-timeout must be positive, got %s", c.BodyReadTimeout)
	}
	if c.MaxBodyBytes <= 0 {
		return fmt.Errorf("max-body-bytes must be positive, got %d", c.MaxBodyBytes)
	}
	if c.UsageQueueSize < minUsageQueueSize {
		return fmt.Errorf("usage-queue-size must be at least %d, got %d", minUsageQueueSize, c.UsageQueueSize)
	}
	if c.SessionTTL <= 0 || c.SessionTTL > maxSessionTTL {
		return fmt.Errorf("session-ttl must be greater than 0 and at most %s, got %s", maxSessionTTL, c.SessionTTL)
	}
	if c.PublicURL != "" {
		u, err := url.Parse(c.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			// The value is not echoed: a mistake here could be a secret.
			return errors.New("public-url: want an http or https URL with a host and no credentials, query or fragment")
		}
	}
	if c.AdminURL != "" {
		u, err := url.Parse(c.AdminURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("admin-url: want an http or https URL with a host and no credentials, query or fragment")
		}
	}
	if strings.TrimSpace(c.DBPath) == "" {
		return errors.New("db-path must not be empty")
	}
	return nil
}

func checkAddr(name, addr string) (port int, err error) {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", name, addr, err)
	}
	port, err = strconv.Atoi(p)
	if err != nil || port < 0 || port > 65535 {
		return 0, fmt.Errorf("invalid %s %q: port must be a number from 0 to 65535", name, addr)
	}
	return port, nil
}
