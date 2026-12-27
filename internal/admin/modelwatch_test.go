package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
	_ "github.com/zapway/zapway/providers/openaicompat"
)

// The model watch lists models through the same address guard as the admin API.
func TestModelListerKeepsTheAddressRules(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer up.Close()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: t.TempDir() + "/gw.db"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	row := store.Provider{ID: "prov_x", Type: "openai-compatible", Slug: "local", BaseURL: up.URL + "/v1"}

	_, err = NewModelLister(Deps{Store: st, Guard: &netguard.Guard{}})(t.Context(), row)
	if err == nil || hits.Load() != 0 || strings.Contains(err.Error(), up.URL) {
		t.Fatalf("err = %v, hits = %d, want a refusal that does not dial", err, hits.Load())
	}
	allowed, err := netguard.New("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewModelLister(Deps{Store: st, Guard: allowed})(t.Context(), row)
	if err != nil || len(got) != 1 || got[0].ID != "m" {
		t.Fatalf("got %v, %v", got, err)
	}
}
