package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
)

// runRecoverAdmin is -recover-admin: the way back in for whoever can run a
// command on the server. The new password goes to stdout only, never a log.
func runRecoverAdmin(ctx context.Context, cfg config, log *slog.Logger, stdout io.Writer) int {
	// Opening SQLite creates the file: a mistyped path must say so.
	if cfg.DatabaseURL.IsZero() {
		if _, err := os.Stat(cfg.DBPath); errors.Is(err, fs.ErrNotExist) {
			log.Error("recovery failed", "error", "database file does not exist", "db_path", cfg.DBPath)
			return 1
		}
	}
	st, backend, err := openStore(ctx, cfg, log)
	if err != nil {
		log.Error("store failed to open", "backend", backend, "error", err)
		return 1
	}
	defer func() {
		if err := st.Close(); err != nil {
			log.Error("store failed to close", "error", err)
		}
	}()
	password, err := admin.RecoverAdmin(ctx, st, auth.NewHasher(auth.HasherOptions{}), cfg.RecoverAdmin, time.Now())
	if err != nil {
		log.Error("recovery failed; nothing was changed", "error", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "Temporary password: %s\n"+
		"Sign in, change it, and set up two-step login again. Two-step login was removed and every session ended.\n", password.Reveal())
	return 0
}
