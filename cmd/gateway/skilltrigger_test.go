package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/skilltrigger"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/pkg/provider"
)

// TestSkillTriggers is the "done when" of WI-70.
func TestSkillTriggers(t *testing.T) {
	var modelCalls atomic.Int64
	up := httptest.NewServer(scriptedModel(t, &modelCalls))
	t.Cleanup(up.Close)

	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	must(t, err)
	t.Cleanup(func() { _ = st.Close() })
	mk, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)))
	must(t, err)
	cipher, err := secrets.NewCipher(mk)
	must(t, err)
	hasher := auth.NewHasher(auth.HasherOptions{Iterations: 1_000})
	_, err = admin.Bootstrap(ctx, st, hasher, admin.BootstrapOptions{Email: "a@example.com", Password: secrets.NewSecret(testAdminPassword)})
	must(t, err)
	mgr := snapshot.NewManager(st, cipher, snapshot.Options{})
	must(t, mgr.Start(ctx))
	t.Cleanup(mgr.Stop)
	log := slog.New(slog.NewJSONHandler(&safeBuffer{}, nil))
	cfg := testConfig("127.0.0.1:0", "127.0.0.1:0")
	g := newGateway(cfg, log, dataplane.Deps{Snapshots: mgr.Holder(), Providers: provider.Default()},
		admin.Deps{Store: st, Cipher: cipher, Providers: provider.Default(), Hasher: hasher})
	must(t, g.start())
	t.Cleanup(func() { _ = g.shutdown(context.Background()) })

	var session string
	api := func(method, path, body string, want int) map[string]any {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, "http://"+g.adminAddr()+"/api/v1"+path, strings.NewReader(body))
		must(t, err)
		r.Header.Set("Content-Type", "application/json")
		if session != "" {
			r.Header.Set("Authorization", "Bearer "+session)
		}
		resp, err := http.DefaultClient.Do(r)
		must(t, err)
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, resp.StatusCode, b, want)
		}
		out := map[string]any{}
		_ = json.Unmarshal(b, &out)
		return out
	}
	login := func(email, password string) string {
		session = ""
		return api("POST", "/auth/login", `{"email":"`+email+`","password":"`+password+`"}`, 200)["token"].(string)
	}
	adminSession := login("a@example.com", testAdminPassword)
	session = adminSession
	const memberPassword = "a long member password 42"
	member := api("POST", "/users", `{"name":"Em","email":"m@example.com","password":"`+memberPassword+`","role":"member"}`, 201)["id"].(string)
	memberSession := login("m@example.com", memberPassword)
	session = adminSession

	prov := api("POST", "/providers", `{"slug":"llm","type":"openai-compatible","base_url":"`+up.URL+`/v1"}`, 201)["id"].(string)
	api("POST", "/models", `{"provider_id":"`+prov+`","name":"one","enabled":true,"pricing_override":{"input_per_mtok":1,"output_per_mtok":1}}`, 201)
	made := api("POST", "/keys", `{"name":"app","user_id":"`+member+`","allowed_models":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true,"expires_at":null}`, 201)
	key, token := made["id"].(string), made["key"].(string)
	newSkill := func(name string) string {
		id := api("POST", "/skills", `{"skill_md":"---\nname: `+name+`\ndescription: d\n---\nAnswer.\n"}`, 201)["id"].(string)
		api("POST", "/skills/"+id+"/versions/1/submit", "", 200)
		api("POST", "/skills/"+id+"/versions/1/approve", "", 200)
		return id
	}
	counted, timed := newSkill("counted"), newSkill("timed")

	var offset atomic.Int64
	clock := func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	later := func(d time.Duration) { offset.Add(int64(d)) }
	engine := func() *skilltrigger.Engine {
		return skilltrigger.New(skilltrigger.Config{Store: st, Cipher: cipher, Gateway: g.dp, Queue: g.skills, Calls: g.calls, Now: clock})
	}
	e := engine()
	g.skills.Start(ctx)
	t.Cleanup(func() { g.skills.Stop(context.Background()) })

	// A member needs a policy of the key that allows skills.
	session = memberSession
	every := `{"skill_id":"` + counted + `","model":"llm/one","kind":"calls","every_calls":1000,"input":"plain"}`
	api("POST", "/keys/"+key+"/skill-triggers", every, 403)
	api("PUT", "/keys/"+key+"/skills-allowed", `{"allowed":true}`, 403)
	session = adminSession
	api("PUT", "/keys/"+key+"/skills-allowed", `{"allowed":true}`, 204)
	waitFor(t, func() bool { info, _ := g.dp.KeyInfo(key); return info.Skills != nil && *info.Skills })
	session = memberSession
	api("POST", "/keys/"+key+"/skill-triggers", `{"skill_id":"`+counted+`","model":"llm/one","kind":"finding","finding":"security"}`, 403)
	first := api("POST", "/keys/"+key+"/skill-triggers", every, 201)["id"].(string)
	api("POST", "/keys/"+key+"/skill-triggers", every, 409)
	session = adminSession

	calls := func(n int) {
		t.Helper()
		var wg sync.WaitGroup
		var failed atomic.Int64
		gate := make(chan struct{}, 16)
		for range n {
			gate <- struct{}{}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-gate }()
				r, _ := http.NewRequestWithContext(ctx, "POST", "http://"+g.dataAddr()+"/v1/chat/completions",
					strings.NewReader(`{"model":"llm/one","messages":[{"role":"user","content":"plain"}]}`))
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(r)
				if err != nil || resp.StatusCode != 200 {
					failed.Add(1)
				}
				if resp != nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
			}()
		}
		wg.Wait()
		if failed.Load() != 0 {
			t.Fatalf("%d app calls failed", failed.Load())
		}
	}
	runs := func(trigger string) []store.SkillRun {
		t.Helper()
		orgs, err := st.ListOrgs(ctx)
		must(t, err)
		all, err := st.ListSkillRuns(ctx, orgs[0].ID, 100)
		must(t, err)
		var out []store.SkillRun
		for _, r := range all {
			if r.TriggerID == trigger {
				out = append(out, r)
			}
		}
		return out
	}
	idle := func(trigger string) {
		t.Helper()
		waitFor(t, func() bool {
			for _, r := range runs(trigger) {
				if r.Status == store.RunQueued || r.Status == store.RunRunning {
					return false
				}
			}
			return true
		})
	}
	tick := func(trigger string, want int) {
		t.Helper()
		e.Tick(ctx)
		if got := len(runs(trigger)); got != want {
			t.Fatalf("%d runs, want %d", got, want)
		}
		idle(trigger)
	}

	calls(999)
	tick(first, 0)
	calls(1)
	tick(first, 1)
	later(time.Hour)
	tick(first, 1) // the skill's own call counted nothing
	if got, err := st.GetSkillTrigger(ctx, first); err != nil || got.Pending != 0 {
		t.Fatalf("pending = %+v, %v", got.Pending, err)
	}
	// 2,000 more calls are two runs, no closer than the gap.
	calls(2000)
	tick(first, 2)
	tick(first, 2)
	later(6 * time.Minute)
	tick(first, 3)
	later(6 * time.Minute)
	tick(first, 3)
	if run := runs(first)[0]; run.Status != store.RunDone || run.Source != store.TriggerCalls {
		t.Errorf("run = %s %s %s", run.Status, run.Source, run.StopReason)
	}

	// The count survives a restart.
	calls(600)
	e.Flush(ctx)
	e = engine()
	calls(400)
	tick(first, 4)

	// One run at a time: a slow scheduled one is not joined by another.
	offset.Store(0) // a schedule's first time is set by the server's clock
	slow := api("POST", "/keys/"+key+"/skill-triggers", `{"skill_id":"`+timed+`","model":"llm/one","kind":"schedule","every_minutes":15,"input":"slow"}`, 201)["id"].(string)
	e.Tick(ctx)
	if len(runs(slow)) != 0 {
		t.Fatal("a schedule ran before its time")
	}
	later(16 * time.Minute)
	e.Tick(ctx)
	waitFor(t, func() bool { return len(runs(slow)) == 1 && runs(slow)[0].Status == store.RunRunning })
	calls(1) // app calls go on while a skill runs
	later(time.Hour)
	e.Tick(ctx)
	if len(runs(slow)) != 1 {
		t.Fatalf("%d runs at once", len(runs(slow)))
	}
	api("POST", "/skill-runs/"+runs(slow)[0].ID+"/cancel", "", 204)
	api("DELETE", "/keys/"+key+"/skill-triggers/"+slow, "", 204)

	// Removing the approval, the permission or the key stops a trigger.
	note := func(want string) {
		t.Helper()
		later(time.Hour)
		calls(1000)
		e.Tick(ctx)
		got, err := st.GetSkillTrigger(ctx, first)
		must(t, err)
		if len(runs(first)) != 4 || !strings.Contains(got.Note, want) {
			t.Errorf("%d runs, note %q, want %q", len(runs(first)), got.Note, want)
		}
	}
	api("PUT", "/keys/"+key+"/skills-allowed", `{"allowed":false}`, 204)
	waitFor(t, func() bool { info, _ := g.dp.KeyInfo(key); return info.Skills != nil && !*info.Skills })
	note("does not allow skills")
	api("PUT", "/keys/"+key+"/skills-allowed", `{"allowed":null}`, 204)
	waitFor(t, func() bool { info, _ := g.dp.KeyInfo(key); return info.Skills == nil })
	note("no policy of the key allows")
	api("PUT", "/keys/"+key+"/skills-allowed", `{"allowed":true}`, 204)
	api("POST", "/skills/"+counted+"/versions/1/reject", `{"note":""}`, 200)
	waitFor(t, func() bool { info, _ := g.dp.KeyInfo(key); return info.Skills != nil })
	note("no approved version")
	api("DELETE", "/keys/"+key, "", 204)
	e.Tick(ctx)
	if _, err := st.GetSkillTrigger(ctx, first); err == nil {
		t.Error("the trigger outlived its key")
	}
}
