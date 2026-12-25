package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

func embedReq(t *testing.T, body string) *canonical.EmbeddingRequest {
	t.Helper()
	var r canonical.EmbeddingRequest
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

const embedOK = `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,-2e-3,3]}],"model":"up","usage":{"prompt_tokens":4,"total_tokens":4}}`

func TestEmbedRequestPathAndBody(t *testing.T) {
	var path, auth, body string
	srv := jsonServer(t, 200, embedOK, func(r *http.Request, b []byte) {
		path, auth, body = r.URL.RequestURI(), r.Header.Get("Authorization"), string(b)
	})
	a := newTestAdapter(t, srv.URL, "api_key", "", pool())
	resp, err := a.Embed(t.Context(), embedReq(t, `{"model":"upstream-id","input":["a", "b"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if path != "/embeddings" || auth != "Bearer "+testSecret {
		t.Fatalf("path=%q auth set=%v", path, auth != "")
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if string(got["model"]) != `"upstream-id"` || string(got["input"]) != `["a","b"]` {
		t.Fatalf("body = %s", body)
	}
	if resp.Model != "up" || resp.Usage == nil || resp.Usage.PromptTokens != 4 || resp.Usage.TotalTokens != 4 {
		t.Fatalf("resp = %+v", resp)
	}
}

func TestEmbedPassesDimensionsEncodingAndExtra(t *testing.T) {
	var body string
	srv := jsonServer(t, 200, embedOK, func(_ *http.Request, b []byte) { body = string(b) })
	a := newTestAdapter(t, srv.URL, "api_key", "", pool())
	_, err := a.Embed(t.Context(), embedReq(t, `{"model":"m","input":"x","dimensions":64,"encoding_format":"float","user":"u1","input_type":"query"}`))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	if m["dimensions"] != float64(64) || m["encoding_format"] != "float" || m["user"] != "u1" || m["input_type"] != "query" {
		t.Fatalf("body = %s", body)
	}
}

func TestEmbedDecodesFloatAndBase64Vectors(t *testing.T) {
	const reply = `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.5, 1e-7]},{"index":1,"embedding":"AAECAw=="}],"model":"m"}`
	srv := jsonServer(t, 200, reply, nil)
	a := newTestAdapter(t, srv.URL, "api_key", "", pool())
	resp, err := a.Embed(t.Context(), embedReq(t, `{"model":"m","input":["a","b"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Data) != 2 || string(resp.Data[0].Embedding) != `[0.5, 1e-7]` || string(resp.Data[1].Embedding) != `"AAECAw=="` {
		t.Fatalf("data = %+v", resp.Data)
	}
	if resp.Data[1].Object != "embedding" || resp.Data[1].Index != 1 {
		t.Fatalf("second = %+v", resp.Data[1])
	}
	if resp.Usage != nil {
		t.Fatalf("usage = %+v, want nil when absent", resp.Usage)
	}
}

func TestEmbedLargeBatchDecodes(t *testing.T) {
	vec := "[" + strings.TrimSuffix(strings.Repeat("0.123456789,", 1536), ",") + "]"
	var sb strings.Builder
	sb.WriteString(`{"object":"list","model":"m","data":[`)
	for i := range canonical.MaxEmbeddingItems {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"object":"embedding","index":%d,"embedding":%s}`, i, vec)
	}
	sb.WriteString(`],"usage":{"prompt_tokens":10,"total_tokens":10}}`)
	srv := jsonServer(t, 200, sb.String(), nil)
	a := newTestAdapter(t, srv.URL, "api_key", "", pool())
	resp, err := a.Embed(t.Context(), embedReq(t, `{"model":"m","input":["a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Data) != canonical.MaxEmbeddingItems || len(resp.Data[2047].Embedding) != len(vec) {
		t.Fatalf("got %d vectors", len(resp.Data))
	}
}

func TestEmbedErrorMapping(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		kind       gwerr.Kind
		retryAfter time.Duration
	}{
		{"400", 400, `{"error":{"message":"bad","type":"invalid_request_error"}}`, gwerr.KindBadRequest, 0},
		{"401", 401, `{"error":{"message":"no"}}`, gwerr.KindAuth, 0},
		{"429 with Retry-After", 429, `{"error":{"message":"slow"}}`, gwerr.KindQuota, 7 * time.Second},
		{"500", 500, `{"error":{"message":"boom"}}`, gwerr.KindRetryable, 0},
		{"502 not JSON", 502, `<html>bad gateway</html>`, gwerr.KindRetryable, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httpServerWithHeader(t, tc.status, tc.body, map[string]string{"Retry-After": "7"})
			a := newTestAdapter(t, srv, "api_key", "", pool())
			_, err := a.Embed(t.Context(), embedReq(t, `{"model":"m","input":"x"}`))
			var ge *gwerr.Error
			if err == nil || !asGwerr(err, &ge) {
				t.Fatalf("err = %v", err)
			}
			if ge.Kind != tc.kind || ge.Status != tc.status {
				t.Fatalf("kind=%s status=%d, want %s/%d", ge.Kind, ge.Status, tc.kind, tc.status)
			}
			if tc.retryAfter != 0 && ge.RetryAfter != tc.retryAfter {
				t.Fatalf("retry-after = %v", ge.RetryAfter)
			}
		})
	}
}

func TestEmbedRejectsUndecodableResponse(t *testing.T) {
	for name, body := range map[string]string{
		"not json":          `nope`,
		"no data":           `{"object":"list","data":[]}`,
		"null embedding":    `{"data":[{"index":0,"embedding":null}]}`,
		"missing embedding": `{"data":[{"index":0}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := jsonServer(t, 200, body, nil)
			a := newTestAdapter(t, srv.URL, "api_key", "", pool())
			_, err := a.Embed(t.Context(), embedReq(t, `{"model":"m","input":"x"}`))
			if gwerr.KindOf(err) != gwerr.KindUpstream {
				t.Fatalf("kind = %v (err %v)", gwerr.KindOf(err), err)
			}
		})
	}
}

func TestEmbedDoesNotMutateRequest(t *testing.T) {
	srv := jsonServer(t, 200, embedOK, nil)
	a := newTestAdapter(t, srv.URL, "api_key", "", pool())
	req := embedReq(t, `{"model":"m","input":["a"],"dimensions":8,"x":1}`)
	before, _ := json.Marshal(req)
	if _, err := a.Embed(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(req)
	if string(before) != string(after) {
		t.Fatalf("request changed: %s -> %s", before, after)
	}
}

// httpServerWithHeader answers every request with status, body and extra headers.
func httpServerWithHeader(t *testing.T, status int, body string, hdr map[string]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func asGwerr(err error, target **gwerr.Error) bool { return errors.As(err, target) }

func TestEmbedReportsCredentialOutcome(t *testing.T) {
	cred := provider.Credential{ID: "c1", Secret: secrets.NewSecret(testSecret)}
	tests := []struct {
		name   string
		status int
		body   string
		wantOK bool
	}{
		{"success", 200, embedOK, true},
		{"auth failure", 401, `{"error":{"message":"no"}}`, false},
		{"undecodable", 200, `nope`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := jsonServer(t, tc.status, tc.body, nil)
			rp := &recordingPool{CredentialPool: provider.StaticPool(cred)}
			a := newTestAdapter(t, srv.URL, "api_key", "", rp)
			_, _ = a.Embed(t.Context(), embedReq(t, `{"model":"m","input":"x"}`))
			if len(rp.reports) != 1 || (rp.reports[0] == nil) != tc.wantOK {
				t.Fatalf("reports = %v", rp.reports)
			}
		})
	}
}

func TestEmbedCustomPath(t *testing.T) {
	var uri string
	srv := jsonServer(t, 200, embedOK, func(r *http.Request, _ []byte) { uri = r.URL.RequestURI() })
	a := New(Options{Manifest: genericManifest(), EmbeddingsPath: func(model string) string {
		return "/deployments/" + model + "/embed?v=1"
	}})
	if err := a.Init(provider.Config{Slug: "t", BaseURL: srv.URL, AuthMode: "api_key"}, pool()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Embed(t.Context(), embedReq(t, `{"model":"dep","input":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if uri != "/deployments/dep/embed?v=1" {
		t.Fatalf("uri = %q", uri)
	}
}

func TestEmbedHonoursContext(t *testing.T) {
	srv := jsonServer(t, 200, embedOK, nil)
	a := newTestAdapter(t, srv.URL, "api_key", "", pool())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.Embed(ctx, embedReq(t, `{"model":"m","input":"x"}`)); err == nil {
		t.Fatal("want an error from a cancelled context")
	}
}
