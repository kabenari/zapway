// Package jobs is the async job queue of the data plane (WI-61): the routes
// under /v1/jobs, the worker and the webhooks. The pipeline itself is the data
// plane's (dataplane.Gateway.ReserveJob and RunJob).
//
// Stored: ids, status, error code and times in the clear; the request (after
// input guardrails), the reply, the webhook address and its signing secret
// encrypted. These routes are the only ones of the data-plane listener that
// write to the database while the client waits.
package jobs

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/store"
)

// Limits.
const (
	maxJobReply    = 8 << 20
	maxActiveJobs  = 100
	maxWebhookURL  = 2048
	jobEnvelopeMax = dataplane.MaxJobRequest + 16<<10
)

// jobHeaders are the client headers a job keeps for its run.
var jobHeaders = []string{"x-gw-metadata", "Anthropic-Version", "Anthropic-Beta"}

// sealed is what is encrypted into a job row's request.
type sealed struct {
	Header map[string]string `json:"header,omitempty"`
	Body   json.RawMessage   `json:"body"`
}

func (s sealed) header() http.Header {
	h := http.Header{}
	for k, v := range s.Header {
		h.Set(k, v)
	}
	return h
}

func unavailable(w http.ResponseWriter) {
	dataplane.WriteError(w, http.StatusServiceUnavailable, "api_error", "jobs_unavailable", "Async jobs need GW_MASTER_KEY to be set on this gateway.")
}

func notFound(w http.ResponseWriter) {
	dataplane.WriteError(w, http.StatusNotFound, "invalid_request_error", "not_found", "No such job.")
}

func invalid(w http.ResponseWriter, message string) {
	dataplane.WriteError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request", message)
}

func allow(methods string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", methods)
		dataplane.WriteError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "Use "+methods+" for this endpoint.")
	}
}

func (r *Runner) routes() {
	r.gw.HandleV1("POST /v1/jobs", r.submit)
	r.gw.HandleV1("/v1/jobs", allow("POST"))
	r.gw.HandleV1("GET /v1/jobs/{id}", r.get)
	r.gw.HandleV1("/v1/jobs/{id}", allow("GET, HEAD"))
	r.gw.HandleV1("POST /v1/jobs/{id}/cancel", r.cancel)
	r.gw.HandleV1("/v1/jobs/{id}/cancel", allow("POST"))
}

// caller authenticates a job route. No body is read before it.
func (r *Runner) caller(w http.ResponseWriter, req *http.Request) (dataplane.Caller, bool) {
	c, ok := r.gw.Authenticate(w, req)
	if !ok {
		return c, false
	}
	if r.store == nil || r.cipher == nil {
		unavailable(w)
		return c, false
	}
	return c, true
}

type jobWebhookView struct {
	Status   string `json:"status"`
	Attempts int    `json:"attempts"`
}

type jobError struct {
	Code   string `json:"code"`
	Status int    `json:"status,omitempty"`
}

type jobView struct {
	ID         string          `json:"id"`
	Object     string          `json:"object"`
	Endpoint   string          `json:"endpoint"`
	Status     store.JobStatus `json:"status"`
	Attempts   int             `json:"attempts"`
	CreatedAt  int64           `json:"created_at"`
	FinishedAt int64           `json:"finished_at,omitempty"`
	ExpiresAt  int64           `json:"expires_at"`
	Error      *jobError       `json:"error,omitempty"`
	Response   json.RawMessage `json:"response,omitempty"`
	Webhook    *jobWebhookView `json:"webhook,omitempty"`
	// WebhookSecret is in the reply to the submission only.
	WebhookSecret string `json:"webhook_secret,omitempty"`
}

func viewOf(j store.Job) jobView {
	v := jobView{ID: j.ID, Object: "job", Endpoint: j.Endpoint, Status: j.Status, Attempts: j.Attempts,
		CreatedAt: j.CreatedAt.Unix(), ExpiresAt: j.ExpiresAt.Unix()}
	if !j.FinishedAt.IsZero() {
		v.FinishedAt = j.FinishedAt.Unix()
	}
	if j.ErrorCode != "" {
		v.Error = &jobError{Code: j.ErrorCode, Status: j.HTTPStatus}
	}
	if j.WebhookState != "" {
		v.Webhook = &jobWebhookView{Status: j.WebhookState, Attempts: j.WebhookAttempts}
	}
	return v
}

func writeJob(w http.ResponseWriter, status int, v jobView) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// webhookAddress checks a webhook URL as far as that goes without resolving
// it. The delivery checks every address it connects to.
func (r *Runner) webhookAddress(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxWebhookURL || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("webhook_url must be an http or https URL without a user name")
	}
	if err := r.guard.CheckHost(u.Hostname()); err != nil {
		return errors.New("webhook_url points at an address that is not allowed")
	}
	return nil
}

func (r *Runner) submit(w http.ResponseWriter, req *http.Request) {
	key, ok := r.caller(w, req)
	if !ok {
		return
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		invalid(w, "The request body could not be read.")
		return
	}
	var in struct {
		Endpoint   string          `json:"endpoint"`
		Request    json.RawMessage `json:"request"`
		WebhookURL string          `json:"webhook_url"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > jobEnvelopeMax || dec.Decode(&in) != nil || len(in.Request) == 0 {
		invalid(w, "The body must be {\"endpoint\", \"request\", \"webhook_url\"?} and at most 1 MiB.")
		return
	}
	if !dataplane.JobEndpoint(in.Endpoint) {
		invalid(w, "'endpoint' must be /v1/chat/completions, /v1/messages, /v1/responses or /v1/embeddings.")
		return
	}
	if in.WebhookURL != "" {
		if err := r.webhookAddress(in.WebhookURL); err != nil {
			invalid(w, err.Error()+".")
			return
		}
	}
	now := r.now()
	n, err := r.store.CountActiveJobs(req.Context(), key.KeyID, now)
	if err != nil {
		r.fail(w, "count", err)
		return
	}
	if n >= maxActiveJobs {
		dataplane.WriteError(w, http.StatusTooManyRequests, "rate_limit_error", "too_many_jobs", "This key has too many unfinished jobs.")
		return
	}

	header := http.Header{}
	env := sealed{Header: map[string]string{}}
	for _, k := range jobHeaders {
		if v := req.Header.Get(k); v != "" {
			env.Header[k] = v
			header.Set(k, v)
		}
	}
	held, err := r.gw.ReserveJob(req.Context(), w, dataplane.JobRequest{Endpoint: in.Endpoint, KeyID: key.KeyID,
		TraceID: dataplane.TraceID(req.Context()), Header: header, Body: in.Request})
	if err != nil {
		r.fail(w, "submit", err)
		return
	}
	if held == nil {
		return // refused; the pipeline wrote why
	}
	accepted := false
	defer func() {
		if !accepted {
			held.Release()
		}
	}()

	j := store.Job{ID: store.NewID(store.PrefixJob), OrgID: key.OrgID, KeyID: key.KeyID, Endpoint: in.Endpoint,
		Status: store.JobQueued, CreatedAt: now.UTC(), ExpiresAt: now.Add(r.retention).UTC()}
	env.Body = held.Body
	plain, err := json.Marshal(env)
	if err == nil {
		j.Request, err = r.cipher.Seal(plain, label(j.ID, "request"))
	}
	var secret string
	if err == nil && in.WebhookURL != "" {
		secret = "whsec_" + rand.Text()
		if j.WebhookURL, err = r.cipher.Seal([]byte(in.WebhookURL), label(j.ID, "webhook_url")); err == nil {
			j.WebhookSecret, err = r.cipher.Seal([]byte(secret), label(j.ID, "webhook_secret"))
		}
	}
	if err == nil {
		err = r.store.CreateJob(req.Context(), j)
	}
	if err != nil {
		r.fail(w, "create", err)
		return
	}
	accepted = true
	r.keep(j.ID, held, j.ExpiresAt)
	r.poke()
	v := viewOf(j)
	v.WebhookSecret = secret
	writeJob(w, http.StatusAccepted, v)
}

// own returns the job named in the path when it is the caller's and still
// alive. Anyone else's job is the same 404 as none.
func (r *Runner) own(w http.ResponseWriter, req *http.Request) (dataplane.Caller, store.Job, bool) {
	key, ok := r.caller(w, req)
	if !ok {
		return key, store.Job{}, false
	}
	j, err := r.store.GetJob(req.Context(), req.PathValue("id"))
	switch {
	case errors.Is(err, store.ErrNotFound) || (err == nil && (j.KeyID != key.KeyID || !r.now().Before(j.ExpiresAt))):
		notFound(w)
	case err != nil:
		r.fail(w, "get", err)
	default:
		return key, j, true
	}
	return key, store.Job{}, false
}

func (r *Runner) get(w http.ResponseWriter, req *http.Request) {
	key, j, ok := r.own(w, req)
	if !ok {
		return
	}
	v := viewOf(j)
	// A key that keeps nothing gets no stored reply, even one stored before.
	if !key.ZeroRetention && j.Result != "" {
		body, err := r.cipher.Open(j.Result, label(j.ID, "result"))
		if err != nil {
			r.fail(w, "open reply", err)
			return
		}
		if json.Valid(body) {
			v.Response = body
		}
	}
	writeJob(w, http.StatusOK, v)
}

func (r *Runner) cancel(w http.ResponseWriter, req *http.Request) {
	_, j, ok := r.own(w, req)
	if !ok {
		return
	}
	end := store.JobResult{Status: store.JobCanceled}
	// The job may move from queued to running, or back, while this runs.
	for _, from := range []store.JobStatus{store.JobQueued, store.JobRunning, store.JobQueued} {
		done, err := r.store.FinishJob(req.Context(), j.ID, from, end, r.now())
		if err != nil {
			r.fail(w, "cancel", err)
			return
		}
		if done {
			r.drop(j.ID)
			r.poke()
			if j, err = r.store.GetJob(req.Context(), j.ID); err != nil {
				r.fail(w, "get", err)
				return
			}
			writeJob(w, http.StatusOK, viewOf(j))
			return
		}
	}
	dataplane.WriteError(w, http.StatusConflict, "invalid_request_error", "job_finished", "The job has already ended.")
}

// fail logs a store or cipher failure and answers 500. The error never holds a
// body or an address.
func (r *Runner) fail(w http.ResponseWriter, op string, err error) {
	r.log.Error("job request failed", "op", op, "error", err.Error())
	dataplane.WriteError(w, http.StatusInternalServerError, "api_error", "internal_error", "The job could not be stored or read.")
}

func label(id, field string) string { return "job\x00" + id + "\x00" + field }

// jobReply collects the reply of a job's run, up to maxJobReply.
type jobReply struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	tooLarge bool
}

func (j *jobReply) Header() http.Header  { return j.header }
func (j *jobReply) WriteHeader(code int) { j.status = code }
func (j *jobReply) Write(p []byte) (int, error) {
	if j.body.Len()+len(p) > maxJobReply {
		j.tooLarge = true
		return len(p), nil
	}
	return j.body.Write(p)
}
