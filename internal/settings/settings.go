// Package settings resolves the instance settings an admin may change while the
// gateway runs. A value given on the server by flag or environment wins over a
// saved one, which wins over the default.
package settings

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// The settings, by their key in the store.
const (
	SecurityChecks = "security.checks"     // on or off
	ModelWatch     = "model_watch.enabled" // on or off
	LogRetention   = "log.retention_days"  // 1 to MaxRetentionDays
)

// Where a value comes from.
const (
	FromServer  = "server"
	FromSaved   = "saved"
	FromDefault = "default"
)

const (
	on  = "on"
	off = "off"
	// MaxRetentionDays is the longest request log retention.
	MaxRetentionDays = 365
	// DefaultRetentionDays is how long the request log is kept unless changed.
	DefaultRetentionDays = 7
	// Poll is how often a replica looks for a changed setting.
	Poll = 5 * time.Second
)

var defaults = map[string]string{SecurityChecks: on, ModelWatch: on, LogRetention: strconv.Itoa(DefaultRetentionDays)}

// ErrServer means the setting is fixed on the server and cannot be saved.
var ErrServer = errors.New("set on the server")

// ErrValue means the value is not one the setting takes.
var ErrValue = errors.New("not a value of this setting")

// Settings reads and saves the instance settings. It is safe for concurrent use.
type Settings struct {
	store  store.Settings
	server map[string]string
	log    *slog.Logger
}

// New returns Settings. server holds the values given by flag or environment,
// by key.
func New(st store.Settings, server map[string]string, log *slog.Logger) *Settings {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Settings{store: st, server: server, log: log}
}

func valid(key, value string) bool {
	if key == LogRetention {
		n, err := strconv.Atoi(value)
		return err == nil && n >= 1 && n <= MaxRetentionDays
	}
	return value == on || value == off
}

// Get returns the value in force and where it comes from.
func (s *Settings) Get(ctx context.Context, key string) (value, source string, err error) {
	if v, ok := s.server[key]; ok {
		return v, FromServer, nil
	}
	v, err := s.store.GetSetting(ctx, key)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !valid(key, v)) {
		return defaults[key], FromDefault, nil
	}
	if err != nil {
		return "", "", err
	}
	return v, FromSaved, nil
}

// Save stores a value. It fails with ErrServer when the server fixes it.
func (s *Settings) Save(ctx context.Context, key, value string) error {
	if _, ok := s.server[key]; ok {
		return ErrServer
	}
	if _, ok := defaults[key]; !ok || !valid(key, value) {
		return ErrValue
	}
	return s.store.SetSetting(ctx, key, value)
}

// Switch formats a switch value.
func Switch(v bool) string {
	if v {
		return on
	}
	return off
}

// On reports whether a switch is on. When the setting cannot be read it is
// taken to be off, so nothing runs that an admin may have stopped.
func (s *Settings) On(ctx context.Context, key string) bool {
	v, _, err := s.Get(ctx, key)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("setting not read", "setting", key, "error", err)
		}
		return false
	}
	return v == on
}

// Retention is the request log retention in force.
func (s *Settings) Retention(ctx context.Context) (time.Duration, error) {
	v, _, err := s.Get(ctx, LogRetention)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, ErrValue
	}
	return time.Duration(n) * 24 * time.Hour, nil
}

// Every runs a job at once and then every interval while enabled, which it asks
// every poll, until ctx ends. Turning the job on runs it within one poll. A nil
// enabled means always.
func Every(ctx context.Context, interval, poll time.Duration, enabled func(context.Context) bool, job func()) {
	t := time.NewTicker(min(poll, interval))
	defer t.Stop()
	var last time.Time
	for {
		switch {
		case enabled != nil && !enabled(ctx):
			last = time.Time{}
		case last.IsZero() || time.Since(last) >= interval:
			last = time.Now()
			job()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
