package jobs

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/postgres"
	"github.com/zapway/zapway/internal/store/postgres/pgtest"
	"github.com/zapway/zapway/internal/telemetry"
)

// onQueues runs a job test with the queue on SQLite, and on Postgres when
// ZW_TEST_POSTGRES_DSN is set.
func onQueues(t *testing.T, test func(t *testing.T, queue func(e *env) store.Store)) {
	t.Run("sqlite", func(t *testing.T) { test(t, func(e *env) store.Store { return e.st }) })
	t.Run("postgres", func(t *testing.T) {
		dsn := pgtest.DSN(t)
		test(t, func(e *env) store.Store {
			s, err := postgres.Open(e.t.Context(), postgres.Options{DSN: dsn})
			must(e.t, err)
			t.Cleanup(func() { _ = s.Close() })
			return s
		})
	})
}

// jobGateway is one gateway process over a shared environment: its own
// admitter and reservations, the same queue.
type jobGateway struct {
	*env
	g     *Runner
	adm   *policy.Admitter
	queue store.Store
	srv   *httptest.Server
	clock *atomic.Int64 // added to the real time
}

func loopbackGuard(t *testing.T) *netguard.Guard {
	t.Helper()
	g, err := netguard.New("127.0.0.1")
	must(t, err)
	return g
}

func newJobGateway(e *env, queue store.Store, mut ...func(*Config)) *jobGateway {
	t := e.t.(*testing.T)
	t.Helper()
	j := &jobGateway{env: e, queue: queue, clock: &atomic.Int64{}}
	now := func() time.Time { return time.Now().Add(time.Duration(j.clock.Load())) }
	cfg := &Config{Store: queue, Cipher: e.dec, Poll: 5 * time.Millisecond, Lease: time.Second,
		Retries:        []time.Duration{time.Millisecond, time.Millisecond},
		WebhookRetries: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond},
		WebhookGuard:   loopbackGuard(t)}
	for _, m := range mut {
		m(cfg)
	}
	j.adm = policy.NewAdmitter(policy.AdmitterOptions{Now: now})
	log := slog.New(slog.NewJSONHandler(e.logs, nil))
	gw := dataplane.New(dataplane.Deps{Snapshots: e.hold, Usage: e.events, Admitter: j.adm, Logger: log, Now: now,
		Options: dataplane.Options{Guard: loopbackGuard(t)}})
	cfg.Logger, cfg.Now = log, now
	j.g = New(gw, *cfg)
	j.srv = httptest.NewServer(gw.Handler())
	t.Cleanup(j.srv.Close)
	t.Cleanup(func() { j.g.Stop(t.Context()) })
	return j
}

func (j *jobGateway) start() { j.g.Start(j.t.Context()) }

type jobAnswer struct {
	status int
	raw    string
	jobView
	Err struct {
		Code string `json:"code"`
	}
}

func (j *jobGateway) call(token, method, path, body string) jobAnswer {
	j.t.Helper()
	r := j.send(token, method, j.srv.URL+path, body)
	defer func() { _ = r.Body.Close() }()
	out := jobAnswer{status: r.StatusCode, raw: readAll(j.t, r)}
	var e struct {
		Error json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal([]byte(out.raw), &e)
	_ = json.Unmarshal(e.Error, &out.Err)
	_ = json.Unmarshal([]byte(out.raw), &out.jobView)
	return out
}

func jobBody(model, webhook string) string {
	b, _ := json.Marshal(map[string]any{"endpoint": "/v1/chat/completions", "webhook_url": webhook,
		"request": map[string]any{"model": model, "messages": []any{map[string]string{"role": "user", "content": sentinelPrompt}}}})
	return string(b)
}

func (j *jobGateway) submit(model, webhook string) jobAnswer {
	j.t.Helper()
	a := j.call(j.token, http.MethodPost, "/v1/jobs", jobBody(model, webhook))
	if a.status != http.StatusAccepted || a.ID == "" || a.Status != store.JobQueued {
		j.t.Fatalf("submit: %d %s", a.status, a.raw)
	}
	return a
}

func eventually(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (j *jobGateway) wait(id string, status store.JobStatus) jobAnswer {
	j.t.Helper()
	var a jobAnswer
	eventually(j.t, "status "+string(status), func() bool {
		a = j.call(j.token, http.MethodGet, "/v1/jobs/"+id, "")
		return a.Status == status
	})
	return a
}

func (j *jobGateway) row(id string) store.Job {
	j.t.Helper()
	row, err := j.queue.GetJob(j.t.Context(), id)
	must(j.t, err)
	return row
}

// events drains the usage events emitted so far.
func (e *env) drain() []telemetry.Event {
	var out []telemetry.Event
	for {
		select {
		case ev := <-e.events.ch:
			out = append(out, ev)
		default:
			return out
		}
	}
}

// jobEnv has provider "paid", priced at 1 USD per million tokens, and counts
// its calls.
func jobEnv(t *testing.T, h http.HandlerFunc) (*env, *upstreamRecorder) {
	t.Helper()
	e := newEnv(t)
	return e, e.addUpstream("paid", h, price)
}

func TestJobSurvivesRestartAndIsBilledOnce(t *testing.T) {
	onQueues(t, func(t *testing.T, queue func(*env) store.Store) {
		e, up := jobEnv(t, okChat)
		e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, reply18k+1, 0)
		q := queue(e)
		first := newJobGateway(e, q)
		job := first.submit("paid/m", "")
		if evs := e.drain(); len(evs) != 0 || up.calls.Load() != 0 {
			t.Fatalf("a submission called the provider or was billed: %v", evs)
		}
		first.srv.Close() // the process ends before it ran anything

		second := newJobGateway(e, q)
		second.start()
		done := second.wait(job.ID, store.JobSucceeded)
		if !strings.Contains(string(done.Response), `"choices"`) || done.Attempts != 1 {
			t.Fatalf("job: %s", done.raw)
		}
		time.Sleep(50 * time.Millisecond) // any second run would happen now
		evs := e.drain()
		if len(evs) != 1 || evs[0].CostNanoUSD == 0 || evs[0].Tags[dataplane.TagSource] != dataplane.SourceJob || evs[0].KeyID != e.keyID {
			t.Fatalf("events = %+v, want one billed", evs)
		}
		if up.calls.Load() != 1 {
			t.Errorf("upstream calls = %d, want 1", up.calls.Load())
		}
	})
}

// A job whose worker died is not sent to the provider again.
func TestInterruptedJobIsNotRunAgain(t *testing.T) {
	onQueues(t, func(t *testing.T, queue func(*env) store.Store) {
		e, up := jobEnv(t, okChat)
		q := queue(e)
		g := newJobGateway(e, q)
		job := g.submit("paid/m", "")
		ok, err := q.ClaimJob(t.Context(), job.ID, time.Now(), time.Now().Add(-time.Second))
		must(t, err)
		if !ok {
			t.Fatal("claim failed")
		}
		g.start()
		done := g.wait(job.ID, store.JobFailed)
		if done.Error == nil || done.Error.Code != "interrupted" || up.calls.Load() != 0 {
			t.Fatalf("job %s, calls %d", done.raw, up.calls.Load())
		}
		if g.row(job.ID).Request != "" {
			t.Error("the request was kept after the job ended")
		}
	})
}

func TestJobCancelReleasesReservation(t *testing.T) {
	onQueues(t, func(t *testing.T, queue func(*env) store.Store) {
		e, up := jobEnv(t, okChat)
		// Room for one reservation only.
		e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 100, 0)
		g := newJobGateway(e, queue(e))
		job := g.submit("paid/m", "")
		if a := g.call(e.token, http.MethodPost, "/v1/jobs", jobBody("paid/m", "")); a.status != http.StatusTooManyRequests {
			t.Fatalf("second submit: %d %s", a.status, a.raw)
		}
		// The reservation is back after a restart too.
		g2 := newJobGateway(e, g.queue, func(c *Config) { c.Poll = time.Hour })
		g2.g.restore(t.Context())
		if a := g2.call(e.token, http.MethodPost, "/v1/jobs", jobBody("paid/m", "")); a.status != http.StatusTooManyRequests {
			t.Fatalf("submit after restart: %d %s", a.status, a.raw)
		}
		if a := g.call(e.token, http.MethodPost, "/v1/jobs/"+job.ID+"/cancel", ""); a.status != 200 || a.Status != store.JobCanceled {
			t.Fatalf("cancel: %d %s", a.status, a.raw)
		}
		g.submit("paid/m", "")
		if a := g.call(e.token, http.MethodPost, "/v1/jobs/"+job.ID+"/cancel", ""); a.status != http.StatusConflict {
			t.Fatalf("cancel twice: %d %s", a.status, a.raw)
		}
		if up.calls.Load() != 0 {
			t.Error("a queued or cancelled job reached the provider")
		}
	})
}

func TestJobCancelWhileRunning(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e, _ := jobEnv(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		once.Do(func() { close(entered) })
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	t.Cleanup(func() { close(release) })
	g := newJobGateway(e, e.st)
	g.start()
	job := g.submit("paid/m", "")
	<-entered
	if a := g.call(e.token, http.MethodPost, "/v1/jobs/"+job.ID+"/cancel", ""); a.status != 200 || a.Status != store.JobCanceled {
		t.Fatalf("cancel: %d %s", a.status, a.raw)
	}
	ev := e.events.next(t)
	if ev.Outcome != telemetry.OutcomeClientClosed || ev.CostNanoUSD != 0 {
		t.Errorf("event = %+v", ev)
	}
	if a := g.call(e.token, http.MethodGet, "/v1/jobs/"+job.ID, ""); a.Status != store.JobCanceled || a.Response != nil {
		t.Errorf("after the run ended: %s", a.raw)
	}
}

func TestJobIsVisibleToItsKeyOnlyAndStoredEncrypted(t *testing.T) {
	onQueues(t, func(t *testing.T, queue func(*env) store.Store) {
		e, _ := jobEnv(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"r","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"`+sentinelReply+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		})
		_, otherToken := e.addKey("second")
		g := newJobGateway(e, queue(e))
		job := g.submit("paid/m", "https://hooks.example.test/SENTINEL-HOOK")
		row := g.row(job.ID)
		for _, v := range []string{row.Request, row.WebhookURL, row.WebhookSecret} {
			if v == "" || strings.Contains(v, "SENTINEL") || strings.Contains(v, "whsec_") || strings.Contains(v, "messages") {
				t.Fatalf("stored value is not ciphertext: %.80q", v)
			}
		}
		g.start()
		done := g.wait(job.ID, store.JobSucceeded)
		if !strings.Contains(string(done.Response), sentinelReply) || done.WebhookSecret != "" {
			t.Fatalf("job: %s", done.raw)
		}
		row = g.row(job.ID)
		if row.Request != "" || row.Result == "" || strings.Contains(row.Result, "SENTINEL") {
			t.Errorf("after the run: request %q, result %.60q", row.Request, row.Result)
		}
		for _, path := range []string{"", "/cancel"} {
			method := http.MethodGet
			if path != "" {
				method = http.MethodPost
			}
			if a := g.call(otherToken, method, "/v1/jobs/"+job.ID+path, ""); a.status != http.StatusNotFound {
				t.Errorf("another key %s: %d %s", path, a.status, a.raw)
			}
			if a := g.call("gw-nobody", method, "/v1/jobs/"+job.ID+path, ""); a.status != http.StatusUnauthorized {
				t.Errorf("no key %s: %d %s", path, a.status, a.raw)
			}
		}
		if logs := e.logs.String(); strings.Contains(logs, "SENTINEL") || strings.Contains(logs, "whsec_") {
			t.Errorf("logs hold a body, address or secret")
		}

		// A key that starts keeping nothing gets no stored reply.
		e.setPolicy(store.ScopeKey, e.keyID, `{"zero_retention":true}`)
		if a := g.call(e.token, http.MethodGet, "/v1/jobs/"+job.ID, ""); a.status != 200 || a.Response != nil {
			t.Errorf("zero_retention read: %d %s", a.status, a.raw)
		}
		e.setPolicy(store.ScopeKey, e.keyID, `{}`)

		// Past its lifetime the job is gone, from the API and the database.
		g.clock.Store(int64(25 * time.Hour))
		eventually(t, "the purge", func() bool {
			_, err := g.queue.GetJob(t.Context(), job.ID)
			return err != nil
		})
		if a := g.call(e.token, http.MethodGet, "/v1/jobs/"+job.ID, ""); a.status != http.StatusNotFound {
			t.Errorf("expired job: %d %s", a.status, a.raw)
		}
	})
}

func TestJobRefusals(t *testing.T) {
	e, up := jobEnv(t, okChat)
	g := newJobGateway(e, e.st)
	refuse := func(name, body string, status int, code string) {
		t.Helper()
		a := g.call(e.token, http.MethodPost, "/v1/jobs", body)
		if a.status != status || a.Err.Code != code {
			t.Errorf("%s: %d %s", name, a.status, a.raw)
		}
	}
	const msgs = `"messages":[{"role":"user","content":"hi"}]`
	refuse("stream", `{"endpoint":"/v1/chat/completions","request":{"model":"paid/m","stream":true,`+msgs+`}}`, 400, "invalid_request")
	refuse("endpoint", `{"endpoint":"/v1/jobs","request":{}}`, 400, "invalid_request")
	refuse("unknown model", jobBody("paid/none", ""), 404, "model_not_found")
	for _, hook := range []string{"ftp://x/y", "http://127.0.0.2.nip.io@x/", "http://169.254.169.254/x", "http://[::1]/x", "http://localhost/x", "http://10.0.0.1/x"} {
		refuse(hook, jobBody("paid/m", hook), 400, "invalid_request")
	}
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["mock/*"]}`)
	refuse("allow list", jobBody("paid/m", ""), 403, "model_not_allowed")
	e.setPolicy(store.ScopeKey, e.keyID, `{"zero_retention":true}`)
	refuse("zero retention", jobBody("paid/m", ""), 403, "zero_retention")
	if n, err := e.st.CountActiveJobs(t.Context(), e.keyID, time.Now()); err != nil || n != 0 {
		t.Errorf("stored %d jobs, %v", n, err)
	}
	if up.calls.Load() != 0 {
		t.Error("the provider was called")
	}

	// Without a master key jobs are off.
	gw := dataplane.New(dataplane.Deps{Snapshots: e.hold})
	New(gw, Config{})
	off := httptest.NewServer(gw.Handler())
	t.Cleanup(off.Close)
	r := e.send(e.token, http.MethodPost, off.URL+"/v1/jobs", jobBody("paid/m", ""))
	defer func() { _ = r.Body.Close() }()
	if body := readAll(t, r); r.StatusCode != 503 || !strings.Contains(body, "jobs_unavailable") {
		t.Errorf("off: %d %s", r.StatusCode, body)
	}
}

// A guardrail redacts before anything is stored.
func TestJobStoresTheGuardedRequest(t *testing.T) {
	e, up := jobEnv(t, okChat)
	e.setPolicy(store.ScopeKey, e.keyID, `{"guardrails":[{"type":"regex","pattern":"SENTINEL-[A-Z]+-[0-9a-f]+","action":"redact","on":"input"}]}`)
	g := newJobGateway(e, e.st)
	job := g.submit("paid/m", "")
	plain, err := e.dec.Open(g.row(job.ID).Request, label(job.ID, "request"))
	must(t, err)
	if strings.Contains(string(plain), sentinelPrompt) {
		t.Errorf("stored unredacted request: %s", plain)
	}
	g.start()
	g.wait(job.ID, store.JobSucceeded)
	if up.calls.Load() != 1 {
		t.Errorf("calls = %d", up.calls.Load())
	}
}

func TestJobRetries(t *testing.T) {
	var n atomic.Int32
	e, _ := jobEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		okChat(w, r)
	})
	g := newJobGateway(e, e.st)
	g.start()
	job := g.submit("paid/m", "")
	if done := g.wait(job.ID, store.JobSucceeded); done.Attempts != 3 {
		t.Errorf("job: %s", done.raw)
	}
	var billed int
	for _, ev := range e.drain() {
		if ev.CostNanoUSD > 0 {
			billed++
		}
	}
	if billed != 1 {
		t.Errorf("billed attempts = %d, want 1", billed)
	}
}

func TestJobWebhook(t *testing.T) {
	onQueues(t, func(t *testing.T, queue func(*env) store.Store) {
		var mu sync.Mutex
		var got []string
		var sigs []string
		hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			defer mu.Unlock()
			got, sigs = append(got, string(b)), append(sigs, r.Header.Get(SignatureHeader))
			if len(got) < 3 {
				w.WriteHeader(http.StatusBadGateway)
			}
		}))
		t.Cleanup(hook.Close)
		e, _ := jobEnv(t, okChat)
		g := newJobGateway(e, queue(e))
		g.start()
		job := g.submit("paid/m", hook.URL)
		eventually(t, "delivery", func() bool {
			a := g.call(e.token, http.MethodGet, "/v1/jobs/"+job.ID, "")
			return a.Webhook != nil && a.Webhook.Status == store.WebhookDelivered && a.Webhook.Attempts == 3
		})
		mu.Lock()
		defer mu.Unlock()
		for i, body := range got {
			ts, _, _ := strings.Cut(strings.TrimPrefix(sigs[i], "t="), ",")
			var sec int64
			must(t, json.Unmarshal([]byte(ts), &sec))
			if want := Sign(job.WebhookSecret, time.Unix(sec, 0), []byte(body)); sigs[i] != want {
				t.Errorf("signature %d = %q, want %q", i, sigs[i], want)
			}
			if !strings.Contains(body, `"status":"succeeded"`) || strings.Contains(body, "choices") {
				t.Errorf("webhook body: %s", body)
			}
		}
	})
}

// The address is checked when it is dialled: a delivery to a private address is
// never made, however the address got into the queue.
func TestJobWebhookCannotReachPrivateAddresses(t *testing.T) {
	var hits atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(hook.Close)
	e, _ := jobEnv(t, okChat)
	lenient := newJobGateway(e, e.st)
	job := lenient.submit("paid/m", hook.URL)
	strict := newJobGateway(e, e.st, func(c *Config) { c.WebhookGuard = nil })
	strict.start()
	eventually(t, "failed delivery", func() bool {
		return strict.row(job.ID).WebhookState == store.WebhookFailed
	})
	if hits.Load() != 0 {
		t.Errorf("the private address was reached %d times", hits.Load())
	}
}
