package settings

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zapway/zapway/internal/store/sqlite"
)

func TestServerThenSavedThenDefault(t *testing.T) {
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ctx := t.Context()
	s := New(st, map[string]string{SecurityChecks: "off"}, nil)
	get := func(key, value, source string) {
		t.Helper()
		v, from, err := s.Get(ctx, key)
		if err != nil || v != value || from != source {
			t.Fatalf("Get(%s) = %s, %s, %v; want %s, %s", key, v, from, err, value, source)
		}
	}
	get(SecurityChecks, "off", FromServer)
	get(ModelWatch, "on", FromDefault)
	get(LogRetention, "7", FromDefault)
	if err := s.Save(ctx, ModelWatch, "off"); err != nil {
		t.Fatal(err)
	}
	get(ModelWatch, "off", FromSaved)
	if s.On(ctx, ModelWatch) {
		t.Fatal("model watch is on")
	}
	if err := s.Save(ctx, SecurityChecks, "on"); !errors.Is(err, ErrServer) {
		t.Fatalf("Save of a server setting = %v", err)
	}
	for _, bad := range []string{"0", "366", "x"} {
		if err := s.Save(ctx, LogRetention, bad); !errors.Is(err, ErrValue) {
			t.Fatalf("Save(%s) = %v", bad, err)
		}
	}
	if err := s.Save(ctx, LogRetention, "30"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Retention(ctx); err != nil || d != 30*24*time.Hour {
		t.Fatalf("Retention = %v, %v", d, err)
	}
}

func TestEveryFollowsTheSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var enabled atomic.Bool
		var runs atomic.Int32
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			Every(ctx, time.Hour, Poll, func(context.Context) bool { return enabled.Load() }, func() { runs.Add(1) })
		}()
		after := func(d time.Duration, want int32) {
			t.Helper()
			time.Sleep(d)
			synctest.Wait()
			if got := runs.Load(); got != want {
				t.Fatalf("ran %d times, want %d", got, want)
			}
		}
		after(time.Minute, 0)
		enabled.Store(true)
		after(Poll, 1)
		after(time.Hour, 2)
		enabled.Store(false)
		after(3*time.Hour, 2)
		enabled.Store(true)
		after(Poll, 3)
		cancel()
		<-done
	})
}
