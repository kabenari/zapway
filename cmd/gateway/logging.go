package main

import (
	"fmt"
	"io"
	"log/slog"
)

// newLogger builds the process logger. format is "json" (production default)
// or "text" (dev). Keys are snake_case.
func newLogger(w io.Writer, level slog.Level, format string) (*slog.Logger, error) {
	opts := &slog.HandlerOptions{Level: level}
	switch format {
	case "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	}
	return nil, fmt.Errorf("invalid log format %q: want json or text", format)
}
