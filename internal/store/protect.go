package store

import (
	"context"
	"time"
)

// Settings of auto-protect and the emergency stop.
const (
	// SettingProtectMode is "off" (the default), "record" or "on".
	SettingProtectMode = "protect.mode"
	// SettingTrafficStopped is "" or the Unix milliseconds all model traffic
	// was stopped at.
	SettingTrafficStopped = "protect.traffic_stopped"
)

// The modes of auto-protect.
const (
	ProtectOff    = "off"
	ProtectRecord = "record"
	ProtectOn     = "on"
)

// KeyProtection is what auto-protect knows about a key.
type KeyProtection struct {
	KeyID  string
	Exempt bool
	// PausedAt is zero for a key that is not paused.
	PausedAt time.Time
	// WouldPauseAt is when record-only mode would last have paused it.
	WouldPauseAt time.Time
	// Reason says why, in words.
	Reason string
	// QuietUntil is until when a resumed key is not judged.
	QuietUntil time.Time
}

// KeyAddress is one caller network of a key.
type KeyAddress struct {
	KeyID, Address      string
	FirstSeen, LastSeen time.Time
}

// TrafficBlocks is what the data plane must refuse.
type TrafficBlocks struct {
	Stopped bool
	// WatchAddresses asks the data plane to note caller networks.
	WatchAddresses bool
	Paused         []string // key ids
}

// Protection stores auto-protect and the emergency stop. Writes that change
// what the data plane refuses signal a config change. Intended for async and
// admin callers only.
type Protection interface {
	ListKeyProtections(ctx context.Context) ([]KeyProtection, error)
	SetKeyExempt(ctx context.Context, keyID string, exempt bool) error
	// PauseKey pauses a key that is neither paused, exempt nor quiet.
	PauseKey(ctx context.Context, keyID, reason string, at time.Time) (bool, error)
	// RecordWouldPause notes, at most once a day, that a key would be paused.
	RecordWouldPause(ctx context.Context, keyID, reason string, at time.Time) (bool, error)
	// ResumeKey resumes a paused key and reports whether it was paused.
	ResumeKey(ctx context.Context, keyID string, quietUntil time.Time) (bool, error)

	SaveKeyAddresses(ctx context.Context, rows []KeyAddress) error
	ListKeyAddresses(ctx context.Context) ([]KeyAddress, error)
	PruneKeyAddresses(ctx context.Context, before time.Time) error

	// SetProtectMode sets SettingProtectMode.
	SetProtectMode(ctx context.Context, mode string) error
	// SetTrafficStopped stops all model traffic at at, or starts it again for
	// a zero at.
	SetTrafficStopped(ctx context.Context, at time.Time) error
	TrafficBlocks(ctx context.Context) (TrafficBlocks, error)
}
