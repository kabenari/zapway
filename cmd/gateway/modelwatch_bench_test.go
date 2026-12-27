package main

import (
	"context"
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
	"github.com/zapway/zapway/internal/modelwatch"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

// The data plane never calls the model watch: it does not even link it.
func TestDataplaneDoesNotImportModelWatch(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "../../internal/dataplane").Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	if strings.Contains(string(out), filepath.ToSlash("internal/modelwatch")) {
		t.Error("internal/dataplane depends on internal/modelwatch")
	}
}

// BenchmarkModelWatch is the WI-66 "done when": a model call through the real
// gateway, with the model watch off and with it reading lists and building
// reports every 250ms, 240 times as often as in production.
func BenchmarkModelWatch(b *testing.B) {
	for _, mode := range []string{"watch-off", "watch-on"} {
		b.Run(mode, func(b *testing.B) {
			up := httptest.NewServer(http.HandlerFunc(fakeOpenAI))
			defer up.Close()
			ctx := b.Context()
			st, gk, _ := seedGatewayStore(b, up.URL)
			mgr := snapshot.NewManager(st, nil, snapshot.Options{})
			if err := mgr.Start(ctx); err != nil {
				b.Fatal(err)
			}
			defer mgr.Stop()
			if mode == "watch-on" {
				w := modelwatch.New(modelwatch.Options{
					Deps: modelwatch.Deps{Store: st}, Interval: 250 * time.Millisecond,
					List: func(context.Context, store.Provider) ([]provider.ModelInfo, error) {
						return []provider.ModelInfo{{ID: "other"}}, nil
					},
				})
				w.Start(ctx)
				defer func() {
					w.Stop()
					if got, err := st.ListModelListings(ctx); err != nil || len(got) == 0 {
						b.Error("the watch never ran")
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
