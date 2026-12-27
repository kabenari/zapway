package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/security"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

// The data plane never calls the security checks: it does not even link them.
func TestDataplaneDoesNotImportSecurity(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "../../internal/dataplane").Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	if strings.Contains(string(out), filepath.ToSlash("internal/security")) {
		t.Error("internal/dataplane depends on internal/security")
	}
}

// BenchmarkModelCall is the WI-48 "done when": a model call through the real
// gateway, with the security checks off and with them scanning a month of usage
// every 250ms, 1200 times as often as in production.
func BenchmarkModelCall(b *testing.B) {
	for _, mode := range []string{"checks-off", "checks-on"} {
		b.Run(mode, func(b *testing.B) {
			up := httptest.NewServer(http.HandlerFunc(fakeOpenAI))
			defer up.Close()
			ctx := b.Context()
			st, gk, keyID := seedGatewayStore(b, up.URL)
			var rows []store.UsageRollup
			for h := range 31 * 24 {
				rows = append(rows, store.UsageRollup{Granularity: store.GranularityMinute,
					BucketStart: time.Now().Add(-time.Duration(h) * time.Hour), KeyID: keyID,
					Provider: "ollama", Model: fmt.Sprintf("m%d", h%5), Status: 200, Requests: 10})
			}
			if err := st.UpsertUsageRollups(ctx, rows); err != nil {
				b.Fatal(err)
			}
			mgr := snapshot.NewManager(st, nil, snapshot.Options{})
			if err := mgr.Start(ctx); err != nil {
				b.Fatal(err)
			}
			defer mgr.Stop()
			if mode == "checks-on" {
				w := security.New(security.Options{Store: st, Snapshots: mgr.Holder(), Interval: 250 * time.Millisecond})
				w.Start(ctx)
				defer func() {
					w.Stop()
					if w.LastScan().IsZero() {
						b.Error("the checks never ran")
					}
				}()
			}
			g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(), dataplane.Deps{
				Snapshots: mgr.Holder(), Providers: provider.Default(),
			}, admin.Deps{})
			if err := g.start(); err != nil {
				b.Fatal(err)
			}
			defer func() { _ = g.shutdown(ctx) }()
			url, key := "http://"+g.dataAddr()+"/v1/chat/completions", gk.Plaintext.Reveal()
			for b.Loop() {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, url,
					strings.NewReader(`{"model":"ollama/llama3.2","messages":[{"role":"user","content":"hi"}]}`))
				if err != nil {
					b.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+key)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					b.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					b.Fatalf("status %d", resp.StatusCode)
				}
			}
		})
	}
}
