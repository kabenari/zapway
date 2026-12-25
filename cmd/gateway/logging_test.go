package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func TestNewLogger(t *testing.T) {
	t.Run("json format emits parseable JSON with snake_case keys", func(t *testing.T) {
		var buf bytes.Buffer
		log, err := newLogger(&buf, slog.LevelInfo, "json")
		if err != nil {
			t.Fatal(err)
		}
		log.Info("hello", "data_addr", ":8080")
		var rec map[string]any
		if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
			t.Fatalf("output is not JSON: %v\n%s", err, buf.String())
		}
		for _, k := range []string{"time", "level", "msg", "data_addr"} {
			if _, ok := rec[k]; !ok {
				t.Errorf("missing key %q in %v", k, rec)
			}
		}
	})
	t.Run("text format emits key=value", func(t *testing.T) {
		var buf bytes.Buffer
		log, err := newLogger(&buf, slog.LevelInfo, "text")
		if err != nil {
			t.Fatal(err)
		}
		log.Info("hello", "data_addr", ":8080")
		if !strings.Contains(buf.String(), "msg=hello") || !strings.Contains(buf.String(), "data_addr=:8080") {
			t.Errorf("unexpected text output: %s", buf.String())
		}
	})
	t.Run("debug is dropped at info level", func(t *testing.T) {
		var buf bytes.Buffer
		log, err := newLogger(&buf, slog.LevelInfo, "json")
		if err != nil {
			t.Fatal(err)
		}
		log.Debug("quiet")
		if buf.Len() != 0 {
			t.Errorf("debug line was emitted: %s", buf.String())
		}
	})
	t.Run("unknown format returns error", func(t *testing.T) {
		if _, err := newLogger(&bytes.Buffer{}, slog.LevelInfo, "xml"); err == nil {
			t.Error("err = nil, want error")
		}
	})
}
