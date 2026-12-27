package admin_test

import (
	"testing"

	"github.com/zapway/zapway/internal/store"
)

func TestSecurityFindings(t *testing.T) {
	f := newFx(t)
	for _, v := range []store.SecurityFinding{
		{ID: "find_mine", OrgID: f.orgID, DedupKey: "a", Kind: "key_unused", Severity: store.SeverityLow, Title: "mine"},
		{ID: "find_other", OrgID: "org_other", DedupKey: "a", Kind: "key_unused", Severity: store.SeverityLow, Title: "other"},
	} {
		if err := f.st.SaveSecurityFinding(t.Context(), v); err != nil {
			t.Fatal(err)
		}
	}
	type list struct {
		Data []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"data"`
		ChecksEnabled bool `json:"checks_enabled"`
	}
	get := func(query string) list {
		t.Helper()
		r := f.do("GET", apiBase+"/security/findings"+query, nil)
		f.must(r, 200)
		var out list
		r.JSON(t, &out)
		return out
	}
	// The fixture runs no checks.
	if got := get(""); len(got.Data) != 1 || got.Data[0].ID != "find_mine" || got.ChecksEnabled {
		t.Fatalf("findings = %+v", got)
	}
	f.must(f.do("PATCH", apiBase+"/security/findings/find_mine", map[string]any{"status": "dismissed"}), 200)
	if got := get(""); len(got.Data) != 0 {
		t.Errorf("open after dismiss = %+v", got)
	}
	if got := get("?status=all"); len(got.Data) != 1 || got.Data[0].Status != "dismissed" {
		t.Errorf("all = %+v", got)
	}
	f.must(f.do("GET", apiBase+"/security/findings?status=nope", nil), 400)
	f.must(f.do("PATCH", apiBase+"/security/findings/find_mine", map[string]any{"status": "resolved"}), 400)
	f.must(f.do("PATCH", apiBase+"/security/findings/find_other", map[string]any{"status": "dismissed"}), 404)
}

// Advisory downloads are off until an admin allows them.
func TestAdvisorySetting(t *testing.T) {
	f := newFx(t)
	get := func() (enabled bool) {
		t.Helper()
		r := f.do("GET", apiBase+"/security/advisories", nil)
		f.must(r, 200)
		var out struct {
			Enabled bool `json:"enabled"`
		}
		r.JSON(t, &out)
		return out.Enabled
	}
	if get() {
		t.Fatal("downloads are allowed by default")
	}
	f.must(f.do("PUT", apiBase+"/security/advisories", map[string]any{"enabled": true}), 200)
	if !get() {
		t.Fatal("not allowed after PUT")
	}
	f.must(f.do("PUT", apiBase+"/security/advisories", map[string]any{}), 400)
}
