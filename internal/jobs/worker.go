package jobs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// Config turns async jobs on. Without Store or Cipher every job route answers
// 503. Zero values of the rest mean the default.
type Config struct {
	Store     store.Jobs
	Cipher    *secrets.Cipher
	Retention time.Duration // how long a job and its reply are kept; default 24h
	Workers   int           // jobs run at once; default 4
	Poll      time.Duration // how often the queue is read; default 1s
	Lease     time.Duration // how long a silent worker keeps a job; default 1m
	Timeout   time.Duration // one attempt, where the config sets none; default 10m
	// Retries are the waits before the second and later attempts.
	Retries []time.Duration // default 5s, 30s
	// WebhookRetries are the waits between webhook deliveries.
	WebhookRetries []time.Duration // default 10s, 1m, 5m, 30m
	// WebhookGuard decides where webhooks may go. Nil allows no private host:
	// the provider allow list is deliberately not used.
	WebhookGuard *netguard.Guard
	Logger       *slog.Logger     // default discard
	Now          func() time.Time // tests only; default time.Now
}

// DefaultRetention is how long a job is kept when nothing else is set.
const DefaultRetention = 24 * time.Hour

const (
	webhookTimeout = 15 * time.Second
	heldCheckEvery = 30 * time.Second
	// SignatureHeader carries "t=<unix>,v1=<hex HMAC-SHA256(secret, t.body)>".
	SignatureHeader = "X-Gw-Signature"
)

type heldJob struct {
	hold    *dataplane.JobHold
	expires time.Time
}

// Runner holds the job routes and the worker of one gateway process.
type Runner struct {
	gw        *dataplane.Gateway
	now       func() time.Time
	timeout   time.Duration
	store     store.Jobs
	cipher    *secrets.Cipher
	retention time.Duration
	workers   int
	poll      time.Duration
	lease     time.Duration
	retries   []time.Duration
	hooks     []time.Duration
	guard     *netguard.Guard
	client    *http.Client
	log       *slog.Logger

	mu      sync.Mutex
	held    map[string]heldJob
	running map[string]context.CancelFunc
	sending int

	wake chan struct{}
	// stop ends the loop; kill then cancels what is still running.
	stop, kill context.CancelFunc
	loop, work sync.WaitGroup
}

func orDefault[T ~int | ~int64](v, def T) T {
	if v <= 0 {
		return def
	}
	return v
}

// New registers the job routes on gw. Call Start to run queued jobs.
func New(gw *dataplane.Gateway, c Config) *Runner {
	r := &Runner{gw: gw, store: c.Store, cipher: c.Cipher, log: c.Logger, now: c.Now,
		retention: orDefault(c.Retention, DefaultRetention), workers: orDefault(c.Workers, 4),
		poll: orDefault(c.Poll, time.Second), lease: orDefault(c.Lease, time.Minute),
		timeout: orDefault(c.Timeout, 10*time.Minute),
		retries: c.Retries, hooks: c.WebhookRetries, guard: c.WebhookGuard,
		held: map[string]heldJob{}, running: map[string]context.CancelFunc{}, wake: make(chan struct{}, 1)}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.retries == nil {
		r.retries = []time.Duration{5 * time.Second, 30 * time.Second}
	}
	if len(r.hooks) == 0 {
		r.hooks = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 30 * time.Minute}
	}
	if r.guard == nil {
		r.guard = &netguard.Guard{}
	}
	r.client = &http.Client{Transport: r.guard.Transport(10 * time.Second), Timeout: webhookTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r.routes()
	return r
}

// Start takes the reservations of queued jobs again and starts the worker.
// Without a store and a cipher it does nothing.
func (r *Runner) Start(ctx context.Context) {
	if r.store == nil || r.cipher == nil {
		return
	}
	loopCtx, stop := context.WithCancel(ctx)
	runCtx, kill := context.WithCancel(ctx)
	r.stop, r.kill = stop, kill
	r.restore(loopCtx)
	r.loop.Add(1)
	go func() {
		defer r.loop.Done()
		t := time.NewTicker(r.poll)
		defer t.Stop()
		checked := time.Now()
		for {
			if time.Since(checked) >= heldCheckEvery {
				checked = time.Now()
				r.checkHeld(loopCtx)
			}
			r.tick(loopCtx, runCtx)
			select {
			case <-loopCtx.Done():
				return
			case <-t.C:
			case <-r.wake:
			}
		}
	}()
}

// Stop stops claiming jobs and waits for the running ones until ctx ends, then
// cancels them. A job cancelled here ends as "interrupted".
func (r *Runner) Stop(ctx context.Context) {
	if r.stop == nil {
		return
	}
	r.stop()
	r.loop.Wait()
	done := make(chan struct{})
	go func() { r.work.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		r.kill()
		<-done
	}
	r.kill()
}

func (r *Runner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// keep remembers the reservation of a queued job.
func (r *Runner) keep(id string, hold *dataplane.JobHold, expires time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.held[id]; ok {
		old.hold.Release()
	}
	r.held[id] = heldJob{hold, expires}
}

// release frees the reservation of job id, if this process holds one.
func (r *Runner) release(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h, ok := r.held[id]; ok {
		h.hold.Release()
		delete(r.held, id)
	}
}

// drop releases a job's reservation and stops its run.
func (r *Runner) drop(id string) {
	r.release(id)
	r.mu.Lock()
	cancel := r.running[id]
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// checkHeld releases the reservations of jobs that are no longer queued, for
// example cancelled through another replica.
func (r *Runner) checkHeld(ctx context.Context) {
	r.mu.Lock()
	ids := make([]string, 0, len(r.held))
	for id := range r.held {
		ids = append(ids, id)
	}
	r.mu.Unlock()
	for _, id := range ids {
		j, err := r.store.GetJob(ctx, id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && j.Status != store.JobQueued) {
			r.release(id)
		}
	}
}

func (r *Runner) open(j store.Job) (sealed, error) {
	var env sealed
	plain, err := r.cipher.Open(j.Request, label(j.ID, "request"))
	if err == nil {
		err = json.Unmarshal(plain, &env)
	}
	return env, err
}

func (r *Runner) request(j store.Job, env sealed) dataplane.JobRequest {
	return dataplane.JobRequest{Endpoint: j.Endpoint, KeyID: j.KeyID, TraceID: rand.Text(),
		Header: env.header(), Body: env.Body, Timeout: r.timeout}
}

// reserve takes the budget reservation of a queued job again. A job whose
// reservation no longer fits keeps none; its run is judged then.
func (r *Runner) reserve(ctx context.Context, j store.Job) {
	env, err := r.open(j)
	if err != nil {
		return // the run reports it
	}
	req := r.request(j, env)
	req.Replay = true
	if held, err := r.gw.ReserveJob(ctx, &jobReply{header: http.Header{}}, req); err == nil && held != nil {
		r.keep(j.ID, held, j.ExpiresAt)
	}
}

func (r *Runner) restore(ctx context.Context) {
	jobs, err := r.store.ListQueuedJobs(ctx, r.now(), 10_000)
	if err != nil {
		r.log.Error("job queue could not be read", "error", err.Error())
		return
	}
	for _, j := range jobs {
		r.mu.Lock()
		_, held := r.held[j.ID]
		r.mu.Unlock()
		if !held {
			r.reserve(ctx, j)
		}
	}
}

// tick tidies the queue, then starts due jobs and webhooks.
func (r *Runner) tick(ctx, runCtx context.Context) {
	now := r.now()
	report := func(op string, err error) {
		if err != nil && ctx.Err() == nil {
			r.log.Error("job queue failed", "op", op, "error", err.Error())
		}
	}
	_, err := r.store.InterruptStaleJobs(ctx, now)
	report("interrupt", err)
	_, err = r.store.PurgeJobs(ctx, now)
	report("purge", err)
	r.mu.Lock()
	for id, h := range r.held {
		if !now.Before(h.expires) {
			h.hold.Release()
			delete(r.held, id)
		}
	}
	free := r.workers - len(r.running)
	sending := r.workers - r.sending
	r.mu.Unlock()

	if free > 0 {
		queued, err := r.store.ListQueuedJobs(ctx, now, 100)
		report("list", err)
		for _, j := range queued {
			if free == 0 {
				break
			}
			if j.RunAfter.After(now) {
				continue
			}
			ok, err := r.store.ClaimJob(ctx, j.ID, now, now.Add(r.lease))
			report("claim", err)
			if !ok {
				continue
			}
			free--
			j.Attempts++
			jctx, cancel := context.WithCancel(runCtx)
			r.mu.Lock()
			r.running[j.ID] = cancel
			r.mu.Unlock()
			r.work.Add(1)
			go func() {
				defer r.work.Done()
				defer func() {
					cancel()
					r.mu.Lock()
					delete(r.running, j.ID)
					r.mu.Unlock()
					r.poke()
				}()
				r.run(jctx, runCtx, j)
			}()
		}
	}

	if sending <= 0 {
		return
	}
	due, err := r.store.ListDueWebhooks(ctx, now, sending)
	report("list webhooks", err)
	for _, j := range due {
		wait := r.hooks[min(j.WebhookAttempts, len(r.hooks)-1)]
		// The claim outlasts the delivery, so no other process repeats it.
		ok, err := r.store.ClaimWebhook(ctx, j.ID, now, now.Add(webhookTimeout+wait))
		report("claim webhook", err)
		if !ok {
			continue
		}
		j.WebhookAttempts++
		r.mu.Lock()
		r.sending++
		r.mu.Unlock()
		r.work.Add(1)
		go func() {
			defer r.work.Done()
			defer func() {
				r.mu.Lock()
				r.sending--
				r.mu.Unlock()
			}()
			r.deliver(runCtx, j, wait)
		}()
	}
}

// retryable reports whether a failed attempt may be tried again: nothing was
// used, and the status says another try could work.
func retryable(status int, ev telemetry.Event) bool {
	if ev.UsageSource != telemetry.UsageNone {
		return false
	}
	switch status {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// run makes one attempt at a claimed job. ctx ends when the job is cancelled
// or the gateway stops (base).
func (r *Runner) run(ctx, base context.Context, j store.Job) {
	// The record of the outcome must survive the cancellation of the run.
	record := context.WithoutCancel(ctx)
	beat := make(chan struct{})
	defer close(beat)
	go func() {
		t := time.NewTicker(r.lease / 3)
		defer t.Stop()
		for {
			select {
			case <-beat:
				return
			case <-t.C:
				ok, err := r.store.ExtendJobLease(record, j.ID, r.now().Add(r.lease))
				if err == nil && !ok {
					r.drop(j.ID) // cancelled elsewhere
				}
			}
		}
	}()
	// The run is admitted again, under the policy and prices of now.
	r.release(j.ID)

	finish := func(res store.JobResult) {
		if _, err := r.store.FinishJob(record, j.ID, store.JobRunning, res, r.now()); err != nil {
			// The lease runs out and the job ends as interrupted.
			r.log.Error("job result could not be stored", "job_id", j.ID, "error", err.Error())
		}
	}
	fail := func(code string) { finish(store.JobResult{Status: store.JobFailed, ErrorCode: code}) }

	env, err := r.open(j)
	if err != nil {
		r.log.Error("job request could not be opened", "job_id", j.ID, "error", err.Error())
		fail("unreadable")
		return
	}
	if !r.gw.KeyUsable(j.KeyID) {
		fail("key_unavailable")
		return
	}
	out := &jobReply{header: http.Header{}, status: http.StatusOK}
	ev, err := r.gw.RunJob(ctx, out, r.request(j, env))
	if err != nil {
		fail("internal_error")
		return
	}
	res := store.JobResult{Status: store.JobSucceeded, HTTPStatus: out.status}
	switch {
	case base.Err() != nil && ev.Outcome != telemetry.OutcomeOK:
		fail("interrupted")
		return
	case out.tooLarge:
		res = store.JobResult{Status: store.JobFailed, ErrorCode: "reply_too_large"}
		finish(res)
		return
	case out.status >= 300 || ev.Outcome != telemetry.OutcomeOK:
		code := ev.ErrorKind
		if code == "" {
			code = "failed"
		}
		if retryable(out.status, ev) && j.Attempts <= len(r.retries) {
			again, err := r.store.RequeueJob(record, j.ID, r.now().Add(r.retries[j.Attempts-1]), out.status, code)
			if err == nil && again {
				r.reserve(record, j)
			}
			return
		}
		res.Status, res.ErrorCode = store.JobFailed, code
		if code == "zero_retention" {
			finish(res)
			return
		}
	}
	if body := bytes.TrimSpace(out.body.Bytes()); len(body) > 0 {
		sealed, err := r.cipher.Seal(body, label(j.ID, "result"))
		if err != nil {
			r.log.Error("job reply could not be sealed", "job_id", j.ID, "error", err.Error())
			fail("internal_error")
			return
		}
		res.Result = sealed
	}
	finish(res)
}

// Sign returns the signature header value of a webhook body sent at t.
func Sign(secret string, t time.Time, body []byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

// deliver posts one webhook: the job's id and status, never its reply. The
// address and the client's error, which would name it, are never logged.
func (r *Runner) deliver(ctx context.Context, j store.Job, wait time.Duration) {
	record := context.WithoutCancel(ctx)
	status := 0
	err := func() error {
		address, err := r.cipher.Open(j.WebhookURL, label(j.ID, "webhook_url"))
		if err != nil {
			return err
		}
		secret, err := r.cipher.Open(j.WebhookSecret, label(j.ID, "webhook_secret"))
		if err != nil {
			return err
		}
		body, err := json.Marshal(viewOf(store.Job{ID: j.ID, Endpoint: j.Endpoint, Status: j.Status, Attempts: j.Attempts,
			CreatedAt: j.CreatedAt, FinishedAt: j.FinishedAt, ExpiresAt: j.ExpiresAt, ErrorCode: j.ErrorCode, HTTPStatus: j.HTTPStatus}))
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, string(address), bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "zapway-webhook")
		req.Header.Set(SignatureHeader, Sign(string(secret), r.now(), body))
		resp, err := r.client.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		if status = resp.StatusCode; status < 200 || status >= 300 {
			return errors.New("not accepted")
		}
		return nil
	}()
	state, next := store.WebhookDelivered, time.Time{}
	switch {
	case err == nil:
	case j.WebhookAttempts > len(r.hooks):
		state = store.WebhookFailed
	default:
		state, next = store.WebhookPending, r.now().Add(wait)
	}
	r.log.Info("webhook", "job_id", j.ID, "attempt", j.WebhookAttempts, "status", status, "delivered", err == nil)
	if err := r.store.SetWebhookState(record, j.ID, state, next); err != nil {
		r.log.Error("webhook state could not be stored", "job_id", j.ID, "error", err.Error())
	}
}
