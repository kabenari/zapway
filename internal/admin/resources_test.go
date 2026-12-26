package admin_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	_ "github.com/zapway/zapway/providers/all" // registers openai-compatible for provider.Default()
)

func keysOf(m map[string]any) []string {
	ks := slices.Sorted(maps.Keys(m))
	return ks
}

func TestDecodeJSON(t *testing.T) {
	const post = apiBase + "/providers"
	tests := []struct {
		name string
		r    req
		opts []fxOpt
		want int
		code string
	}{
		{"unknown field", req{body: `{"slug":"a","type":"openai-compatible","bogus":1}`}, nil, 400, "invalid_request"},
		{"trailing data", req{body: `{"slug":"a"} {"slug":"b"}`}, nil, 400, "invalid_request"},
		{"empty body", req{body: ``, contentType: "application/json"}, nil, 400, "invalid_request"},
		{"not JSON", req{body: `{`}, nil, 400, "invalid_request"},
		{"array instead of object", req{body: `[]`}, nil, 400, "invalid_request"},
		{"wrong field type", req{body: `{"slug":5}`}, nil, 400, "invalid_request"},
		{"wrong content type", req{body: `{}`, contentType: "text/plain"}, nil, 415, "unsupported_media_type"},
		{"over the size limit", req{body: `{"slug":"` + strings.Repeat("a", 200) + `"}`}, []fxOpt{withMaxBody(64)}, 413, "payload_too_large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFx(t, tt.opts...)
			r := tt.r
			r.method, r.path, r.token = "POST", post, f.token
			got := f.send(r)
			if got.Code != tt.want || got.errCode(t) != tt.code {
				t.Errorf("= %d %s, want %d %s", got.Code, got.Body, tt.want, tt.code)
			}
		})
	}
}

func TestResponsesAreNoStore(t *testing.T) {
	f := newFx(t)
	for _, r := range []req{
		{method: "GET", path: apiBase + "/openapi.yaml"},
		{method: "GET", path: apiBase + "/keys"},
		{method: "GET", path: apiBase + "/keys", token: f.token},
		{method: "GET", path: apiBase + "/keys/nope", token: f.token},
		{method: "GET", path: "/api/v2/nothing"},
	} {
		got := f.send(r)
		if got.Header.Get("Cache-Control") != "no-store" || got.Header.Get("x-gw-trace-id") == "" {
			t.Errorf("%s %s (%d): headers = %v", r.method, r.path, got.Code, got.Header)
		}
	}
}

func TestUnknownRoutesAreJSON(t *testing.T) {
	f := newFx(t)
	got := f.send(req{method: "GET", path: apiBase + "/nothing"})
	if got.Code != 404 || got.errCode(t) != "not_found" || got.Header.Get("Content-Type") != "application/json" {
		t.Errorf("unknown path = %d %s", got.Code, got.Body)
	}
	got = f.send(req{method: "PUT", path: apiBase + "/keys/abc"})
	if got.Code != 405 || got.errCode(t) != "method_not_allowed" || got.Header.Get("Allow") != "DELETE, GET, PATCH" {
		t.Errorf("wrong method = %d %s allow=%q", got.Code, got.Body, got.Header.Get("Allow"))
	}
}

func TestListPagination(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("p1")
	for i := range 5 {
		f.mkModel(pid, fmt.Sprintf("m%d", i))
		f.mkKey(fmt.Sprintf("k%d", i))
	}
	f.mkProvider("p2")
	f.mkProvider("p3")

	for _, path := range []string{"/providers", "/models", "/keys"} {
		t.Run(path, func(t *testing.T) {
			type page struct {
				Data      []idBody `json:"data"`
				NextAfter *string  `json:"next_after"`
			}
			var all page
			f.do("GET", apiBase+path, nil).JSON(t, &all)
			if all.NextAfter != nil || len(all.Data) < 3 {
				t.Fatalf("full list = %+v", all)
			}
			var got []string
			after := ""
			for range 10 {
				var p page
				q := apiBase + path + "?limit=2"
				if after != "" {
					q += "&after=" + after
				}
				f.do("GET", q, nil).JSON(t, &p)
				for _, d := range p.Data {
					got = append(got, d.ID)
				}
				if p.NextAfter == nil {
					break
				}
				after = *p.NextAfter
			}
			var want []string
			for _, d := range all.Data {
				want = append(want, d.ID)
			}
			if !slices.Equal(got, want) {
				t.Errorf("paged ids = %v, want %v", got, want)
			}
			if r := f.do("GET", apiBase+path+"?after=nope", nil); r.Code != 400 {
				t.Errorf("bad after = %d, want 400", r.Code)
			}
			for _, l := range []string{"0", "1001", "x"} {
				if r := f.do("GET", apiBase+path+"?limit="+l, nil); r.Code != 400 {
					t.Errorf("limit=%s = %d, want 400", l, r.Code)
				}
			}
		})
	}
}

func TestProviderCRUD(t *testing.T) {
	f := newFx(t)
	r := f.do("POST", apiBase+"/providers", map[string]any{
		"slug": "ollama", "type": "openai-compatible", "base_url": "http://127.0.0.1:11434/v1",
		"settings": map[string]any{"auth_mode": "none"},
	})
	id := f.must(r, 201)
	var shape map[string]any
	r.JSON(t, &shape)
	wantKeys := []string{"base_url", "created_at", "enabled", "id", "name", "settings", "slug", "type", "updated_at"}
	if !slices.Equal(keysOf(shape), wantKeys) {
		t.Errorf("keys = %v, want %v", keysOf(shape), wantKeys)
	}
	if shape["name"] != "ollama" || shape["enabled"] != true || shape["slug"] != "ollama" {
		t.Errorf("defaults wrong: %v", shape)
	}

	var got struct {
		BaseURL string `json:"base_url"`
		Name    string
		Enabled bool
	}
	f.do("GET", apiBase+"/providers/"+id, nil).JSON(t, &got)
	if got.BaseURL != "http://127.0.0.1:11434/v1" {
		t.Errorf("get = %+v", got)
	}

	r = f.do("PATCH", apiBase+"/providers/"+id, map[string]any{"name": "Local Ollama", "enabled": false, "base_url": "http://127.0.0.1:11435/v1"})
	f.must(r, 200)
	r.JSON(t, &got)
	if got.Name != "Local Ollama" || got.Enabled || got.BaseURL != "http://127.0.0.1:11435/v1" {
		t.Errorf("patch = %+v", got)
	}
	f.must(f.do("PATCH", apiBase+"/providers/"+id, map[string]any{"base_url": "ftp://x"}), 400)

	f.must(f.do("DELETE", apiBase+"/providers/"+id, nil), 204)
	f.must(f.do("GET", apiBase+"/providers/"+id, nil), 404)
	f.must(f.do("DELETE", apiBase+"/providers/"+id, nil), 404)
}

func TestProviderValidation(t *testing.T) {
	ok := func(m map[string]any) map[string]any {
		base := map[string]any{"slug": "good", "type": "openai-compatible", "base_url": "http://127.0.0.1:9/v1"}
		maps.Copy(base, m)
		return base
	}
	tests := []struct {
		name string
		body map[string]any
		want int
		code string
	}{
		{"slug with a slash", ok(map[string]any{"slug": "a/b"}), 400, "invalid_request"},
		{"empty slug", ok(map[string]any{"slug": ""}), 400, "invalid_request"},
		{"uppercase slug", ok(map[string]any{"slug": "Good"}), 400, "invalid_request"},
		{"unknown type", ok(map[string]any{"type": "nope"}), 400, "unknown_provider_type"},
		{"base_url without a scheme", ok(map[string]any{"base_url": "example.com/v1"}), 400, "invalid_request"},
		{"base_url with a query", ok(map[string]any{"base_url": "http://x.test/v1?k=1"}), 400, "invalid_request"},
		{"base_url with credentials", ok(map[string]any{"base_url": fmt.Sprintf("http://%s@x.test/v1", "user:pass")}), 400, "invalid_request"},
		{"base_url missing but required", ok(map[string]any{"base_url": ""}), 400, "invalid_provider_config"},
		{"unknown settings key", ok(map[string]any{"settings": map[string]any{"bogus": "x"}}), 400, ""},
		{"manifest secret field in settings", ok(map[string]any{"settings": map[string]any{"api_key": "sk-leak"}}), 400, "invalid_request"},
		{"unknown auth_mode", ok(map[string]any{"settings": map[string]any{"auth_mode": "magic"}}), 400, "invalid_request"},
		{"settings not an object", ok(map[string]any{"settings": []int{1}}), 400, "invalid_request"},
		{"name too long", ok(map[string]any{"name": strings.Repeat("n", 121)}), 400, "invalid_request"},
		{"valid", ok(nil), 201, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFx(t)
			got := f.do("POST", apiBase+"/providers", tt.body)
			if got.Code != tt.want || (tt.code != "" && got.errCode(t) != tt.code) {
				t.Errorf("= %d %s, want %d %s", got.Code, got.Body, tt.want, tt.code)
			}
			if strings.Contains(string(got.Body), "sk-leak") {
				t.Error("error echoed the secret")
			}
		})
	}
	t.Run("duplicate slug", func(t *testing.T) {
		f := newFx(t)
		f.mkProvider("dup")
		got := f.do("POST", apiBase+"/providers", ok(map[string]any{"slug": "dup"}))
		if got.Code != 409 || got.errCode(t) != "conflict" {
			t.Errorf("= %d %s", got.Code, got.Body)
		}
	})
}

func TestProviderSlugAndTypeAreImmutable(t *testing.T) {
	f := newFx(t)
	id := f.mkProvider("fixed")
	for _, body := range []map[string]any{{"slug": "other"}, {"type": "openai"}} {
		got := f.do("PATCH", apiBase+"/providers/"+id, body)
		if got.Code != 400 || !strings.Contains(string(got.Body), "immutable") {
			t.Errorf("%v = %d %s", body, got.Code, got.Body)
		}
	}
}

func TestProviderDeleteCascades(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("casc")
	mid := f.mkModel(pid, "m")
	cid := f.must(f.do("POST", apiBase+"/providers/"+pid+"/credentials", map[string]any{"secret": "s3cret-value"}), 201)
	f.must(f.do("DELETE", apiBase+"/providers/"+pid, nil), 204)
	if _, err := f.st.GetModel(t.Context(), mid); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("model after delete: %v", err)
	}
	if _, err := f.st.GetCredential(t.Context(), cid); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("credential after delete: %v", err)
	}
}

func TestProviderTypesList(t *testing.T) {
	f := newFx(t)
	var out struct {
		Data []struct{ ID string }
	}
	f.do("GET", apiBase+"/provider-types", nil).JSON(t, &out)
	if !slices.ContainsFunc(out.Data, func(m struct{ ID string }) bool { return m.ID == "openai-compatible" }) {
		t.Errorf("provider types = %+v", out.Data)
	}
}

const credSecret = "sk-test-SECRET-1234567890"

func (f *fx) mkCred(providerID string) string {
	f.t.Helper()
	return f.must(f.do("POST", apiBase+"/providers/"+providerID+"/credentials", map[string]any{"label": "main", "secret": credSecret}), 201)
}

func TestCredentialCreateEncrypts(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("enc")
	id := f.mkCred(pid)
	row, err := f.st.GetCredential(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(row.Ciphertext, "v"+strconv.Itoa(row.KeyVersion)+":") || strings.Contains(row.Ciphertext, credSecret) || row.KeyVersion < 1 {
		t.Errorf("row = %v ciphertext=%q", row, row.Ciphertext)
	}
	pt, err := f.cipher.Decrypt(row.Ciphertext, secrets.CredentialAAD(row.ID))
	if err != nil || pt.Reveal() != credSecret {
		t.Errorf("decrypt = %v", err)
	}
}

func TestCredentialSecretNeverReturned(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("leak")
	var bodies [][]byte
	r := f.do("POST", apiBase+"/providers/"+pid+"/credentials", map[string]any{"label": "main", "secret": credSecret})
	id := f.must(r, 201)
	bodies = append(bodies, r.Body)
	bodies = append(bodies, f.do("GET", apiBase+"/providers/"+pid+"/credentials", nil).Body)
	bodies = append(bodies, f.do("GET", apiBase+"/providers/"+pid, nil).Body)
	bodies = append(bodies, f.do("PATCH", apiBase+"/providers/"+pid+"/credentials/"+id, map[string]any{"label": "renamed"}).Body)
	rot := f.do("PATCH", apiBase+"/providers/"+pid+"/credentials/"+id, map[string]any{"secret": credSecret + "-rotated"})
	bodies = append(bodies, rot.Body)
	// Rejected requests must not echo the secret either.
	bodies = append(bodies, f.do("POST", apiBase+"/providers/"+pid+"/credentials", map[string]any{"secret": credSecret, "weight": 0}).Body)

	row, err := f.st.GetCredential(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{credSecret, row.Ciphertext, base64.StdEncoding.EncodeToString([]byte(credSecret)),
		base64.RawURLEncoding.EncodeToString([]byte(credSecret)), hex.EncodeToString([]byte(credSecret))}
	for i, b := range bodies {
		for _, bad := range forbidden {
			if bytes.Contains(b, []byte(bad)) {
				t.Errorf("response %d contains %q: %s", i, bad, b)
			}
		}
	}
	logs := f.logs.String()
	for _, bad := range forbidden {
		if strings.Contains(logs, bad) {
			t.Errorf("log contains %q", bad)
		}
	}
	if !strings.Contains(logs, "admin request") {
		t.Error("expected request logs to be captured")
	}
}

func TestCredentialRotateKeepsID(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("rot")
	id := f.mkCred(pid)
	before, _ := f.st.GetCredential(t.Context(), id)

	f.must(f.do("PATCH", apiBase+"/providers/"+pid+"/credentials/"+id, map[string]any{"label": "only-label", "weight": 5, "enabled": false}), 200)
	mid, _ := f.st.GetCredential(t.Context(), id)
	if mid.Ciphertext != before.Ciphertext || mid.Label != "only-label" || mid.Weight != 5 || mid.Enabled {
		t.Errorf("patch without secret changed the ciphertext or lost fields: %+v", mid)
	}

	f.must(f.do("PATCH", apiBase+"/providers/"+pid+"/credentials/"+id, map[string]any{"secret": "a-new-secret-value"}), 200)
	after, _ := f.st.GetCredential(t.Context(), id)
	if after.ID != id || after.Ciphertext == before.Ciphertext {
		t.Fatalf("ciphertext not replaced: %+v", after)
	}
	pt, err := f.cipher.Decrypt(after.Ciphertext, secrets.CredentialAAD(id))
	if err != nil || pt.Reveal() != "a-new-secret-value" {
		t.Errorf("decrypt rotated = %v", err)
	}
	if _, err := f.cipher.Decrypt(before.Ciphertext, secrets.CredentialAAD(id)); err != nil {
		t.Errorf("sanity: old ciphertext should still decrypt on its own: %v", err)
	}
}

func TestCredentialWithoutMasterKey(t *testing.T) {
	f := newFx(t, withoutCipher())
	pid := f.mkProvider("nokey")
	got := f.do("POST", apiBase+"/providers/"+pid+"/credentials", map[string]any{"secret": credSecret})
	if got.Code != 409 || got.errCode(t) != "master_key_not_configured" || !strings.Contains(string(got.Body), "GW_MASTER_KEY") {
		t.Errorf("= %d %s", got.Code, got.Body)
	}
	if rows, _ := f.st.ListCredentials(t.Context(), pid); len(rows) != 0 {
		t.Errorf("rows written: %d", len(rows))
	}
}

func TestCredentialBounds(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("bounds")
	tests := []struct {
		name string
		body map[string]any
		want int
	}{
		{"weight 0", map[string]any{"secret": "x", "weight": 0}, 400},
		{"weight 1001", map[string]any{"secret": "x", "weight": 1001}, 400},
		{"weight 1000", map[string]any{"secret": "x", "weight": 1000}, 201},
		{"empty secret", map[string]any{"secret": ""}, 400},
		{"missing secret", map[string]any{"label": "x"}, 400},
		{"secret over the limit", map[string]any{"secret": strings.Repeat("a", secrets.MaxSecretSize+1)}, 400},
		{"secret at the limit", map[string]any{"secret": strings.Repeat("a", secrets.MaxSecretSize)}, 201},
		{"secret not a string", map[string]any{"secret": 5}, 400},
		{"long label", map[string]any{"secret": "x", "label": strings.Repeat("l", 121)}, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := f.do("POST", apiBase+"/providers/"+pid+"/credentials", tt.body); got.Code != tt.want {
				t.Errorf("= %d %.200s, want %d", got.Code, got.Body, tt.want)
			}
		})
	}
}

func TestCredentialCrossOrgIs404(t *testing.T) {
	f := newFx(t)
	o := f.seedOtherOrg()
	base := apiBase + "/providers/" + o.providerID + "/credentials"
	for name, r := range map[string]resp{
		"list":            f.do("GET", base, nil),
		"create":          f.do("POST", base, map[string]any{"secret": "x"}),
		"patch":           f.do("PATCH", base+"/"+o.credID, map[string]any{"label": "x"}),
		"delete":          f.do("DELETE", base+"/"+o.credID, nil),
		"get provider":    f.do("GET", apiBase+"/providers/"+o.providerID, nil),
		"patch provider":  f.do("PATCH", apiBase+"/providers/"+o.providerID, map[string]any{"name": "x"}),
		"delete provider": f.do("DELETE", apiBase+"/providers/"+o.providerID, nil),
	} {
		if r.Code != 404 {
			t.Errorf("%s = %d, want 404", name, r.Code)
		}
	}
	// A credential of another provider of the same org is also 404.
	mine := f.mkProvider("mine")
	if r := f.do("DELETE", apiBase+"/providers/"+mine+"/credentials/"+o.credID, nil); r.Code != 404 {
		t.Errorf("credential under the wrong provider = %d, want 404", r.Code)
	}
	if _, err := f.st.GetCredential(t.Context(), o.credID); err != nil {
		t.Errorf("foreign credential was deleted: %v", err)
	}
}

func TestModelCRUD(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("acme")
	r := f.do("POST", apiBase+"/models", map[string]any{
		"provider_id": pid, "name": "echo", "upstream_id": "up-echo",
		"pricing_override": map[string]any{"input_per_mtok": 1}, "capabilities": []string{"chat", "stream"},
	})
	id := f.must(r, 201)
	var m struct {
		Slug, Name   string
		UpstreamID   string `json:"upstream_id"`
		Enabled      bool
		Pricing      json.RawMessage `json:"pricing_override"`
		Capabilities []string
	}
	r.JSON(t, &m)
	if m.Slug != "acme/echo" || m.UpstreamID != "up-echo" || !m.Enabled || len(m.Capabilities) != 2 {
		t.Errorf("create = %+v", m)
	}
	r = f.do("PATCH", apiBase+"/models/"+id, map[string]any{"upstream_id": "new-up", "enabled": false})
	f.must(r, 200)
	r.JSON(t, &m)
	if m.UpstreamID != "new-up" || m.Enabled || m.Name != "echo" || len(m.Capabilities) != 2 {
		t.Errorf("patch = %+v", m)
	}
	var list struct{ Data []idBody }
	f.do("GET", apiBase+"/models?provider_id="+pid, nil).JSON(t, &list)
	if len(list.Data) != 1 || list.Data[0].ID != id {
		t.Errorf("list = %+v", list)
	}
	f.must(f.do("DELETE", apiBase+"/models/"+id, nil), 204)
	f.must(f.do("GET", apiBase+"/models/"+id, nil), 404)
}

func TestModelUpstreamIDDefaultsToName(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("defs")
	id := f.mkModel(pid, "gpt-x")
	row, err := f.st.GetModel(t.Context(), id)
	if err != nil || row.UpstreamID != "gpt-x" {
		t.Errorf("row = %+v, %v", row, err)
	}
}

func TestModelNameWithSlash(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("huggingface")
	r := f.do("POST", apiBase+"/models", map[string]any{"provider_id": pid, "name": "meta-llama/Llama-3.1-8B"})
	f.must(r, 201)
	var m struct{ Slug string }
	r.JSON(t, &m)
	if m.Slug != "huggingface/meta-llama/Llama-3.1-8B" {
		t.Errorf("slug = %q", m.Slug)
	}
}

func TestModelValidation(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("val")
	f.mkModel(pid, "taken")
	caps33 := make([]string, 33)
	for i := range caps33 {
		caps33[i] = "c"
	}
	tests := []struct {
		name string
		body map[string]any
		want int
		code string
	}{
		{"whitespace in name", map[string]any{"provider_id": pid, "name": "a b"}, 400, "invalid_request"},
		{"empty name", map[string]any{"provider_id": pid, "name": ""}, 400, "invalid_request"},
		{"name too long", map[string]any{"provider_id": pid, "name": strings.Repeat("n", 201)}, 400, "invalid_request"},
		{"pricing not an object", map[string]any{"provider_id": pid, "name": "x1", "pricing_override": []int{1}}, 400, "invalid_request"},
		{"pricing too large", map[string]any{"provider_id": pid, "name": "x2", "pricing_override": map[string]string{"k": strings.Repeat("v", 5000)}}, 400, "invalid_request"},
		{"capabilities not an array", map[string]any{"provider_id": pid, "name": "x3", "capabilities": "chat"}, 400, "invalid_request"},
		{"capabilities with empty string", map[string]any{"provider_id": pid, "name": "x4", "capabilities": []string{""}}, 400, "invalid_request"},
		{"too many capabilities", map[string]any{"provider_id": pid, "name": "x5", "capabilities": caps33}, 400, "invalid_request"},
		{"unknown provider", map[string]any{"provider_id": "prov_nope", "name": "x6"}, 400, "invalid_reference"},
		{"duplicate name in provider", map[string]any{"provider_id": pid, "name": "taken"}, 409, "conflict"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := f.do("POST", apiBase+"/models", tt.body)
			if got.Code != tt.want || got.errCode(t) != tt.code {
				t.Errorf("= %d %.200s, want %d %s", got.Code, got.Body, tt.want, tt.code)
			}
		})
	}
	mid := f.mkModel(pid, "patchme")
	if got := f.do("PATCH", apiBase+"/models/"+mid, map[string]any{"provider_id": pid}); got.Code != 400 {
		t.Errorf("patch provider_id = %d, want 400", got.Code)
	}
	if got := f.do("PATCH", apiBase+"/models/"+mid, map[string]any{"name": "taken"}); got.Code != 409 {
		t.Errorf("rename to a duplicate = %d, want 409", got.Code)
	}
}

func TestModelCrossOrgIs404(t *testing.T) {
	f := newFx(t)
	o := f.seedOtherOrg()
	for name, r := range map[string]resp{
		"get":                      f.do("GET", apiBase+"/models/"+o.modelID, nil),
		"patch":                    f.do("PATCH", apiBase+"/models/"+o.modelID, map[string]any{"enabled": false}),
		"delete":                   f.do("DELETE", apiBase+"/models/"+o.modelID, nil),
		"list by foreign provider": f.do("GET", apiBase+"/models?provider_id="+o.providerID, nil),
	} {
		if r.Code != 404 {
			t.Errorf("%s = %d, want 404", name, r.Code)
		}
	}
	if got := f.do("POST", apiBase+"/models", map[string]any{"provider_id": o.providerID, "name": "x"}); got.Code != 400 || got.errCode(t) != "invalid_reference" {
		t.Errorf("create under a foreign provider = %d %s", got.Code, got.Body)
	}
	var list struct{ Data []idBody }
	f.do("GET", apiBase+"/models", nil).JSON(t, &list)
	for _, d := range list.Data {
		if d.ID == o.modelID {
			t.Error("foreign model appears in the list")
		}
	}
}

func TestKeyCreateReturnsPlaintextOnce(t *testing.T) {
	f := newFx(t)
	r := f.do("POST", apiBase+"/keys", keyBody("ci"))
	id := f.must(r, 201)
	var created struct {
		Key    string `json:"key"`
		Prefix string `json:"prefix"`
	}
	r.JSON(t, &created)
	if !strings.HasPrefix(created.Key, "gw-") || created.Prefix != secrets.DisplayPrefix(created.Key) {
		t.Fatalf("created = %+v", created)
	}
	if r.Header.Get("Cache-Control") != "no-store" {
		t.Error("create response is cacheable")
	}

	for name, body := range map[string][]byte{
		"get":   f.do("GET", apiBase+"/keys/"+id, nil).Body,
		"list":  f.do("GET", apiBase+"/keys", nil).Body,
		"patch": f.do("PATCH", apiBase+"/keys/"+id, map[string]any{"name": "ci2"}).Body,
	} {
		var m any
		_ = json.Unmarshal(body, &m)
		if bytes.Contains(body, []byte(created.Key)) || bytes.Contains(body, []byte(`"key"`)) || bytes.Contains(body, []byte("key_hash")) {
			t.Errorf("%s response leaks the key: %s", name, body)
		}
	}
	row, err := f.st.GetVirtualKey(t.Context(), id)
	if err != nil || row.KeyHash != secrets.HashKey(created.Key) || row.KeyPrefix != created.Prefix {
		t.Errorf("row = %+v, %v", row, err)
	}
	for _, p := range []string{f.dbPath, f.dbPath + "-wal"} {
		if b, err := os.ReadFile(filepath.Clean(p)); err == nil && bytes.Contains(b, []byte(created.Key)) {
			t.Errorf("plaintext key found in %s", p)
		}
	}
	if strings.Contains(f.logs.String(), created.Key) {
		t.Error("plaintext key found in the log")
	}
}

func TestKeyDefaultsOwnerToActor(t *testing.T) {
	f := newFx(t)
	id, _ := f.mkKey("mine")
	var k struct {
		UserID *string `json:"user_id"`
		TeamID *string `json:"team_id"`
	}
	f.do("GET", apiBase+"/keys/"+id, nil).JSON(t, &k)
	if k.UserID == nil || *k.UserID != f.adminID || k.TeamID != nil {
		t.Errorf("owner = %+v", k)
	}
}

func TestKeyValidation(t *testing.T) {
	f := newFx(t)
	meta17 := map[string]string{}
	for i := range 17 {
		meta17[fmt.Sprintf("k%d", i)] = "v"
	}
	past := f.clock.Now().Add(-time.Hour).Format(time.RFC3339)
	tests := []struct {
		name string
		body map[string]any
		code string
	}{
		{"empty name", map[string]any{"name": ""}, "invalid_request"},
		{"long name", map[string]any{"name": strings.Repeat("n", 121)}, "invalid_request"},
		{"unknown team", map[string]any{"name": "k", "team_id": "team_nope"}, "invalid_reference"},
		{"unknown user", map[string]any{"name": "k", "user_id": "usr_nope"}, "invalid_reference"},
		{"unknown config", map[string]any{"name": "k", "config_id": "cfg_nope"}, "invalid_reference"},
		{"expiry in the past", map[string]any{"name": "k", "expires_at": past}, "invalid_request"},
		{"too many metadata keys", map[string]any{"name": "k", "metadata": meta17}, "invalid_request"},
		{"long metadata value", map[string]any{"name": "k", "metadata": map[string]string{"a": strings.Repeat("v", 257)}}, "invalid_request"},
		{"long metadata key", map[string]any{"name": "k", "metadata": map[string]string{strings.Repeat("k", 65): "v"}}, "invalid_request"},
		{"metadata not strings", map[string]any{"name": "k", "metadata": map[string]any{"a": 1}}, "invalid_request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var body any = tt.body
			if m, ok := body.(map[string]any); ok {
				full := keyBody("k", m) // complete limits, so only the case's fault is left
				if _, named := m["name"]; !named {
					delete(full, "name")
				}
				body = full
			}
			got := f.do("POST", apiBase+"/keys", body)
			if got.Code != 400 || got.errCode(t) != tt.code {
				t.Errorf("= %d %.200s, want 400 %s", got.Code, got.Body, tt.code)
			}
		})
	}
	future := f.clock.Now().Add(24 * time.Hour).Format(time.RFC3339)
	if got := f.do("POST", apiBase+"/keys", keyBody("ok", map[string]any{"expires_at": future, "metadata": map[string]string{"team": "x"}})); got.Code != 201 {
		t.Errorf("valid key = %d %s", got.Code, got.Body)
	}
}

func TestKeyPatch(t *testing.T) {
	f := newFx(t)
	future := f.clock.Now().Add(24 * time.Hour).Format(time.RFC3339)
	r := f.do("POST", apiBase+"/keys", keyBody("p", map[string]any{"expires_at": future}))
	id := f.must(r, 201)
	before, _ := f.st.GetVirtualKey(t.Context(), id)
	cfg, err := f.st.CreateConfig(t.Context(), store.Config{OrgID: f.orgID, Name: "c1", Body: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	type key struct {
		Disabled  bool
		ExpiresAt *string `json:"expires_at"`
		ConfigID  *string `json:"config_id"`
		Name      string
	}
	patch := func(body map[string]any) key {
		t.Helper()
		r := f.do("PATCH", apiBase+"/keys/"+id, body)
		f.must(r, 200)
		var k key
		r.JSON(t, &k)
		return k
	}
	if k := patch(map[string]any{"disabled": true}); !k.Disabled || k.ExpiresAt == nil || k.Name != "p" {
		t.Errorf("disable = %+v (an absent field must stay unchanged)", k)
	}
	if k := patch(map[string]any{"disabled": false}); k.Disabled {
		t.Errorf("re-enable = %+v", k)
	}
	if k := patch(map[string]any{"expires_at": nil}); k.ExpiresAt != nil {
		t.Errorf("clearing expires_at with null = %+v", k)
	}
	if k := patch(map[string]any{"config_id": cfg.ID}); k.ConfigID == nil || *k.ConfigID != cfg.ID {
		t.Errorf("set config = %+v", k)
	}
	if k := patch(map[string]any{"config_id": nil}); k.ConfigID != nil {
		t.Errorf("clear config = %+v", k)
	}
	after, _ := f.st.GetVirtualKey(t.Context(), id)
	if after.KeyHash != before.KeyHash || after.KeyPrefix != before.KeyPrefix {
		t.Error("hash or prefix changed by PATCH")
	}
	// Failures.
	f.must(f.do("PATCH", apiBase+"/keys/"+id, map[string]any{"expires_at": f.clock.Now().Add(-time.Hour).Format(time.RFC3339)}), 400)
	f.must(f.do("PATCH", apiBase+"/keys/"+id, map[string]any{"user_id": nil}), 400) // would leave no owner
	f.must(f.do("PATCH", apiBase+"/keys/"+id, map[string]any{"config_id": "cfg_nope"}), 400)
	f.must(f.do("PATCH", apiBase+"/keys/"+id, map[string]any{"key_hash": "x"}), 400)
}

func TestKeyDeleteCascadesPolicyAndBudget(t *testing.T) {
	f := newFx(t)
	id, _ := f.mkKey("doomed")
	ctx := t.Context()
	if _, err := f.st.UpsertPolicy(ctx, store.ScopeKey, id, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.UpsertBudget(ctx, store.Budget{ScopeType: store.ScopeKey, ScopeID: id, Period: store.PeriodDaily, LimitNanoUSD: 100, ResetAt: f.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	f.must(f.do("DELETE", apiBase+"/keys/"+id, nil), 204)
	if _, err := f.st.GetPolicy(ctx, store.ScopeKey, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("policy after delete: %v", err)
	}
	if _, err := f.st.GetBudget(ctx, store.ScopeKey, id, store.PeriodDaily); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("budget after delete: %v", err)
	}
	f.must(f.do("DELETE", apiBase+"/keys/"+id, nil), 404)
}

func TestKeyCrossOrgIs404(t *testing.T) {
	f := newFx(t)
	o := f.seedOtherOrg()
	for name, r := range map[string]resp{
		"get":    f.do("GET", apiBase+"/keys/"+o.keyID, nil),
		"patch":  f.do("PATCH", apiBase+"/keys/"+o.keyID, map[string]any{"disabled": true}),
		"delete": f.do("DELETE", apiBase+"/keys/"+o.keyID, nil),
	} {
		if r.Code != 404 {
			t.Errorf("%s = %d, want 404", name, r.Code)
		}
	}
	var list struct{ Data []idBody }
	f.do("GET", apiBase+"/keys", nil).JSON(t, &list)
	for _, d := range list.Data {
		if d.ID == o.keyID {
			t.Error("foreign key appears in the list")
		}
	}
	if got := f.do("POST", apiBase+"/keys", keyBody("k")); got.Code != 201 {
		t.Fatalf("create = %d", got.Code)
	}
	if _, err := f.st.GetVirtualKey(t.Context(), o.keyID); err != nil {
		t.Errorf("foreign key was deleted: %v", err)
	}
	_ = http.StatusOK
}

func TestModelPricingOverrideValidation(t *testing.T) {
	f := newFx(t)
	pid := f.mkProvider("price")
	big := strings.Repeat("9", 5000)
	tests := []struct {
		name string
		raw  string
		want int // status on create; update expects 200 where this is 201
	}{
		{"valid full", `{"input_per_mtok":1.5,"output_per_mtok":2,"cached_input_per_mtok":0.5}`, 201},
		{"valid partial", `{"output_per_mtok":9}`, 201},
		{"empty object", `{}`, 201},
		{"unknown key", `{"input_per_mtok":1,"bogus":2}`, 400},
		{"negative", `{"input_per_mtok":-1}`, 400},
		{"string value", `{"input_per_mtok":"1"}`, 400},
		{"above cap", `{"input_per_mtok":1000001}`, 400},
		{"oversized", `{"input_per_mtok":` + big + `}`, 400},
	}
	for i, tt := range tests {
		t.Run("create/"+tt.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"provider_id":%q,"name":"m%d","pricing_override":%s}`, pid, i, tt.raw)
			got := f.do("POST", apiBase+"/models", json.RawMessage(body))
			if got.Code != tt.want {
				t.Fatalf("= %d %.200s, want %d", got.Code, got.Body, tt.want)
			}
			if tt.want == 400 && got.errCode(t) != "invalid_request" {
				t.Errorf("code = %s, want invalid_request", got.errCode(t))
			}
			if tt.want == 201 {
				var m struct {
					P map[string]float64 `json:"pricing_override"`
				}
				got.JSON(t, &m)
				var want map[string]float64
				if err := json.Unmarshal([]byte(tt.raw), &want); err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(m.P, want) {
					t.Errorf("stored %v, want %v", m.P, want)
				}
			}
		})
	}
	mid := f.mkModel(pid, "patchprice")
	for _, tt := range tests {
		t.Run("update/"+tt.name, func(t *testing.T) {
			got := f.do("PATCH", apiBase+"/models/"+mid, json.RawMessage(`{"pricing_override":`+tt.raw+`}`))
			want := tt.want
			if want == 201 {
				want = 200
			}
			if got.Code != want {
				t.Fatalf("= %d %.200s, want %d", got.Code, got.Body, want)
			}
		})
	}
}
