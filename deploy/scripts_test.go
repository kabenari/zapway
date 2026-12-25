package deploy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// These tests run the helper scripts for real, against a temp copy of the tree
// and, for bootstrap.sh, a fake admin API on loopback. They need bash, curl, jq
// and perl (the smoke library's millisecond clock) and skip without them.

func needTools(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
}

// stageTree copies the scripts into a temp tree laid out like the repo
// (deploy/ and scripts/smoke/lib.sh) and returns its root.
func stageTree(t *testing.T, scripts ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, s := range scripts {
		dst := filepath.Join(root, s)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			t.Fatal(err)
		}
		var src string
		if strings.HasPrefix(s, "scripts/") {
			src = filepath.Join("..", s)
		} else {
			src = strings.TrimPrefix(s, "deploy/")
		}
		if err := os.WriteFile(dst, []byte(read(t, src)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// runScript runs `bash script args...` in dir with exactly the given
// environment (plus PATH and HOME) and returns stdout, stderr and the exit code.
func runScript(t *testing.T, dir string, env []string, script string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", append([]string{script}, args...)...) //nolint:gosec // runs the repo's own scripts from a temp copy
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}, env...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run %s: %v", script, err)
	}
	return so.String(), se.String(), code
}

func TestInitEnvScript(t *testing.T) {
	needTools(t, "bash", "head", "base64", "tr")
	root := stageTree(t, "deploy/init-env.sh")
	script := filepath.Join(root, "deploy", "init-env.sh")
	envFile := filepath.Join(root, "deploy", ".env")

	stdout, stderr, code := runScript(t, root, nil, script)
	if code != 0 {
		t.Fatalf("exit %d\nstderr: %s", code, stderr)
	}
	info, err := os.Stat(envFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf(".env mode = %v, want 0600", info.Mode().Perm())
	}

	vars := map[string]string{}
	for l := range strings.SplitSeq(read(t, envFile), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			vars[k] = v
		}
	}
	key, err := base64.StdEncoding.DecodeString(vars["GW_MASTER_KEY"])
	if err != nil || len(key) != 32 {
		t.Errorf("GW_MASTER_KEY: want standard base64 of 32 bytes, got %d bytes (err %v)", len(key), err)
	}
	pw := vars["GW_ADMIN_PASSWORD"]
	if len(pw) != 24 || strings.ContainsAny(pw, "+/= ") {
		t.Errorf("GW_ADMIN_PASSWORD has length %d or non-URL-safe characters", len(pw))
	}
	if vars["GW_ADMIN_EMAIL"] != "admin@zapway.local" || vars["ZW_OLLAMA_MODEL"] != "llama3.2:1b" {
		t.Errorf("unexpected defaults: %v", vars)
	}
	for _, secret := range []string{pw, vars["GW_MASTER_KEY"]} {
		if strings.Contains(stdout+stderr, secret) {
			t.Error("the script printed a secret")
		}
	}
	if !strings.Contains(stdout, "Back up GW_MASTER_KEY") {
		t.Errorf("stdout lacks the master-key backup warning:\n%s", stdout)
	}

	before := read(t, envFile)
	stdout, _, code = runScript(t, root, nil, script)
	if code != 0 || !strings.Contains(stdout, "not overwriting") {
		t.Errorf("second run: exit %d, stdout %q, want exit 0 and 'not overwriting'", code, stdout)
	}
	if read(t, envFile) != before {
		t.Error("the second run changed deploy/.env")
	}
	leftovers, _ := filepath.Glob(filepath.Join(root, "deploy", ".env.*"))
	if len(leftovers) != 0 {
		t.Errorf("temp files left behind: %v", leftovers)
	}
}

// fakeAdmin is an in-memory stand-in for the admin API paths bootstrap.sh uses.
type fakeAdmin struct {
	mu        sync.Mutex
	providers []map[string]any
	models    []map[string]any
	keys      []map[string]any
	posts     []string // "METHOD path" of every write, in order
	lastKey   string
	probes    int
}

func (f *fakeAdmin) handler(t *testing.T, pageSize int) http.Handler {
	t.Helper()
	page := func(w http.ResponseWriter, r *http.Request, items []map[string]any) {
		// Cursor paging by index so the script's `after` handling is exercised.
		start := 0
		if a := r.URL.Query().Get("after"); a != "" {
			for i, it := range items {
				if it["id"] == a {
					start = i + 1
				}
			}
		}
		end := min(start+pageSize, len(items))
		var next any
		if end < len(items) {
			next = items[end-1]["id"]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": items[start:end], "next_after": next})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Email, Password string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b.Email != "admin@example.com" || b.Password != "pw-for-test-0123456789" {
			http.Error(w, `{"error":"bad login"}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"token":"zws_test"}`))
	})
	authed := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer zws_test" {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			h(w, r)
		}
	}
	create := func(w http.ResponseWriter, r *http.Request, list *[]map[string]any, id string, extra map[string]any) map[string]any {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["id"] = id
		maps.Copy(body, extra)
		*list = append(*list, body)
		f.posts = append(f.posts, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(body)
		return body
	}
	mux.HandleFunc("/api/v1/providers", authed(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			create(w, r, &f.providers, "prov-1", nil)
			return
		}
		page(w, r, f.providers)
	}))
	mux.HandleFunc("/api/v1/models", authed(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			create(w, r, &f.models, "model-1", nil)
			return
		}
		var mine []map[string]any
		for _, m := range f.models {
			if m["provider_id"] == r.URL.Query().Get("provider_id") {
				mine = append(mine, m)
			}
		}
		page(w, r, mine)
	}))
	mux.HandleFunc("/api/v1/keys", authed(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			f.lastKey = "gw-test-key-" + strings.Repeat("x", len(f.keys)+1)
			created := create(w, r, &f.keys, "key-"+f.lastKey[len(f.lastKey)-1:], map[string]any{"key": f.lastKey})
			delete(created, "key") // the list view must not return plaintext
			return
		}
		page(w, r, f.keys)
	}))
	mux.HandleFunc("/api/v1/auth/logout", authed(func(w http.ResponseWriter, r *http.Request) {
		f.posts = append(f.posts, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	return mux
}

func TestBootstrapScript(t *testing.T) {
	needTools(t, "bash", "curl", "jq", "perl")
	f := &fakeAdmin{}
	adminSrv := httptest.NewServer(f.handler(t, 1)) // one item per page: paging is exercised
	defer adminSrv.Close()
	// The data plane answers 401 twice (snapshot not published yet), then 404 for
	// the unknown probe model, which is what a known key gets.
	dataSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.probes++
		if f.probes <= 2 {
			http.Error(w, `{"error":{"message":"invalid key"}}`, http.StatusUnauthorized)
			return
		}
		http.Error(w, `{"error":{"message":"model not found"}}`, http.StatusNotFound)
	}))
	defer dataSrv.Close()

	root := stageTree(t, "deploy/bootstrap.sh", "scripts/smoke/lib.sh")
	script := filepath.Join(root, "deploy", "bootstrap.sh")
	env := []string{"GW_ADMIN_URL=" + adminSrv.URL, "GW_URL=" + dataSrv.URL}
	envFile := filepath.Join(root, "deploy", ".env")
	if err := os.WriteFile(envFile, []byte("GW_ADMIN_EMAIL=admin@example.com\nGW_ADMIN_PASSWORD=pw-for-test-0123456789\nZW_OLLAMA_MODEL=llama3.2:1b\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("missing deploy/.env exits 2 and says how to fix it", func(t *testing.T) {
		clean := stageTree(t, "deploy/bootstrap.sh", "scripts/smoke/lib.sh")
		stdout, stderr, code := runScript(t, clean, env, filepath.Join(clean, "deploy", "bootstrap.sh"))
		if code != 2 || stdout != "" || !strings.Contains(stderr, "deploy/init-env.sh") {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 2, empty stdout, a pointer to init-env.sh", code, stdout, stderr)
		}
	})

	t.Run("wrong password exits 1 and never prints it", func(t *testing.T) {
		stdout, stderr, code := runScript(t, root, append(env, "GW_ADMIN_PASSWORD=wrong-password-123456"), script)
		if code != 1 || stdout != "" || strings.Contains(stderr, "wrong-password-123456") {
			t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})

	t.Run("fresh stack registers the model and mints one key", func(t *testing.T) {
		stdout, stderr, code := runScript(t, root, env, script)
		if code != 0 {
			t.Fatalf("exit %d\nstderr: %s", code, stderr)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		want := "export GW_KEY=" + f.lastKey + "\nexport SMOKE_MODELS=ollama/llama3.2:1b\n"
		if stdout != want {
			t.Errorf("stdout = %q, want exactly %q", stdout, want)
		}
		if strings.Contains(stderr, f.lastKey) || strings.Contains(stderr, "pw-for-test-0123456789") {
			t.Errorf("stderr leaks a secret:\n%s", stderr)
		}
		if len(f.providers) != 1 || f.providers[0]["type"] != "openai-compatible" || f.providers[0]["base_url"] != "http://ollama:11434/v1" {
			t.Errorf("provider = %v", f.providers)
		}
		if s, _ := f.providers[0]["settings"].(map[string]any); s["auth_mode"] != "none" {
			t.Errorf("provider settings = %v, want auth_mode none", f.providers[0]["settings"])
		}
		if len(f.models) != 1 || f.models[0]["name"] != "llama3.2:1b" || f.models[0]["upstream_id"] != "llama3.2:1b" || f.models[0]["provider_id"] != "prov-1" {
			t.Errorf("model = %v", f.models)
		}
		if len(f.keys) != 1 || f.keys[0]["name"] != "quickstart" {
			t.Errorf("keys = %v, want one named quickstart", f.keys)
		}
		if f.probes < 3 {
			t.Errorf("data-plane probes = %d, want the script to wait out the 401s", f.probes)
		}
		if last := f.posts[len(f.posts)-1]; last != "POST /api/v1/auth/logout" {
			t.Errorf("last request = %q, want a logout", last)
		}
	})

	t.Run("second run is idempotent and mints no key", func(t *testing.T) {
		f.mu.Lock()
		writes := len(f.posts)
		f.mu.Unlock()
		stdout, stderr, code := runScript(t, root, env, script)
		if code != 0 || stdout != "" {
			t.Fatalf("exit %d, stdout %q\nstderr: %s", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "--new-key") {
			t.Errorf("stderr should point at --new-key:\n%s", stderr)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		// Only the logout may have been written since.
		if got := f.posts[writes:]; len(got) != 1 || got[0] != "POST /api/v1/auth/logout" {
			t.Errorf("writes on the second run = %v, want only a logout", got)
		}
	})

	t.Run("--new-key mints a second key under a new name", func(t *testing.T) {
		stdout, stderr, code := runScript(t, root, env, script, "--new-key")
		if code != 0 {
			t.Fatalf("exit %d\nstderr: %s", code, stderr)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if !strings.HasPrefix(stdout, "export GW_KEY="+f.lastKey+"\n") {
			t.Errorf("stdout = %q, want the new key", stdout)
		}
		if len(f.keys) != 2 || !strings.HasPrefix(f.keys[1]["name"].(string), "quickstart-") {
			t.Errorf("keys = %v, want a second key named quickstart-<unix>", f.keys)
		}
		if len(f.providers) != 1 || len(f.models) != 1 {
			t.Errorf("provider and model must not be duplicated: %d, %d", len(f.providers), len(f.models))
		}
	})
}
