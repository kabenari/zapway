package guardcheck

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/netguard"
)

const (
	// maxText is the most text one check takes.
	maxText  = 256 << 10
	maxReply = 4 << 20
)

// Spec is one check that reaches a key, as the snapshot holds it.
type Spec struct {
	ID, Name string
	Updated  time.Time
	Check    Check
	Secrets  map[string]string
	// Broken says why the check can only fail, such as a secret that cannot be
	// opened; "" for a working one.
	Broken Failure
}

// Checks are the checks of a key, split by direction. A nil Checks has none.
type Checks struct{ Input, Output []Spec }

// Options configure a Runner.
type Options struct {
	Guard *netguard.Guard // nil allows no private host
	Judge JudgeFunc       // nil: judge checks fail
}

// Runner runs checks. It is safe for concurrent use.
type Runner struct {
	env   Env
	mu    sync.Mutex
	cache map[string]built
}

type built struct {
	updated time.Time
	checker Checker
	err     error
}

// NewRunner returns a Runner with a guarded client.
func NewRunner(o Options) *Runner {
	if o.Guard == nil {
		o.Guard = &netguard.Guard{}
	}
	return &Runner{cache: map[string]built{}, env: Env{
		HTTP: &http.Client{
			Transport: limited{o.Guard.Transport(10 * time.Second)},
			// A redirect could carry the text and the credential elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		CheckHost: o.Guard.CheckHost,
		Listed:    o.Guard.Listed,
		Judge:     o.Judge,
	}}
}

// limited cuts off a reply over maxReply with an error.
type limited struct{ next http.RoundTripper }

func (l limited) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := l.next.RoundTrip(r)
	if err == nil {
		resp.Body = &cappedBody{ReadCloser: resp.Body, left: maxReply}
	}
	return resp, err
}

type cappedBody struct {
	io.ReadCloser
	left int
}

func (b *cappedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.left -= n; b.left < 0 {
		return 0, FailAnswer
	}
	return n, err
}

// New makes the Checker of a check, to validate it.
func (r *Runner) New(c Check, secrets map[string]string) (Checker, error) {
	k, ok := Lookup(c.Kind)
	if !ok {
		return nil, FailKind
	}
	return k.New(Config{Settings: maps.Clone(c.Settings), Secrets: secrets, Env: r.env})
}

// checker returns the Checker of s, built once per version of its guardrail.
func (r *Runner) checker(s Spec) (Checker, error) {
	if s.Updated.IsZero() {
		return r.New(s.Check, s.Secrets) // a tried check is not kept
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.cache[s.ID]
	if !ok || !b.updated.Equal(s.Updated) {
		b.updated = s.Updated
		b.checker, b.err = r.New(s.Check, s.Secrets)
		r.cache[s.ID] = b
	}
	return b.checker, b.err
}

// Outcome verdicts.
const (
	VerdictBlocked  = "blocked"
	VerdictRedacted = "redacted"
	VerdictAudit    = "audit"
	VerdictFailed   = "failed"
)

// Outcome is what one check did, when it did anything.
type Outcome struct {
	Guardrail, Verdict string
	// Reason is the fixed phrase of a failure.
	Reason Failure
}

// Result is what the checks of one text decided together.
type Result struct {
	// Blocked says a check's verdict refuses the text.
	Blocked bool
	// Failed says a check that blocks on failure could not be completed.
	Failed bool
	// Texts replaces the texts sent; nil leaves them.
	Texts    []string
	Outcomes []Outcome
}

// Stop reports whether the text must not go on as it is.
func (r Result) Stop() bool { return r.Blocked || r.Failed }

type answer struct {
	v   Verdict
	err error
}

// Run runs every check of specs over texts at once. unreadable says the
// content could not be turned into text, which fails each check. With no text
// nothing is sent.
func (r *Runner) Run(ctx context.Context, specs []Spec, dir Direction, texts []string, unreadable bool) Result {
	var res Result
	if len(specs) == 0 || len(texts) == 0 && !unreadable {
		return res
	}
	var broken Failure
	if unreadable {
		broken = FailUnreadable
	} else {
		total := 0
		for _, t := range texts {
			total += len(t)
		}
		if total > maxText {
			broken = FailTooLong
		}
	}

	all, cancel := context.WithCancel(ctx)
	defer cancel()
	answers := make([]answer, len(specs))
	var wg sync.WaitGroup
	for i, s := range specs {
		if broken != "" {
			answers[i].err = broken
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i] = r.one(all, s, dir, texts)
			if s.Check.Mode == ModeAct && answers[i].err == nil && answers[i].v.Action == Block {
				cancel() // a block wins
			}
		}()
	}
	wg.Wait()

	// The caller gave up: nothing is decided, and nothing may pass for checked.
	if ctx.Err() != nil {
		res.Failed = slices.ContainsFunc(specs, func(s Spec) bool {
			return s.Check.Mode == ModeAct && s.Check.OnError == OnErrorBlock
		})
		return res
	}
	blocked := false
	for i, s := range specs {
		blocked = blocked || s.Check.Mode == ModeAct && answers[i].err == nil && answers[i].v.Action == Block
	}
	var replacers []int
	for i, s := range specs {
		a := answers[i]
		switch {
		case a.err != nil:
			// Cancelled because another check blocked.
			if blocked && errors.Is(a.err, context.Canceled) {
				continue
			}
			res.fail(s, a.err)
		case a.v.Action == Allow:
		case s.Check.Mode == ModeRecord:
			res.add(s, VerdictAudit)
		case a.v.Action == Block:
			res.Blocked = true
			res.add(s, VerdictBlocked)
		default:
			replacers = append(replacers, i)
		}
	}
	if res.Stop() || len(replacers) == 0 {
		return res
	}
	// One replacement is applied. The others are asked again about the changed
	// text, one after another.
	current := answers[replacers[0]].v.Texts
	res.add(specs[replacers[0]], VerdictRedacted)
	for _, i := range replacers[1:] {
		s := specs[i]
		res.add(s, VerdictRedacted)
		switch a := r.one(ctx, s, dir, current); {
		case a.err != nil:
			res.fail(s, a.err)
		case a.v.Action == Block:
			res.Blocked = true
			res.add(s, VerdictBlocked)
		case a.v.Action == Replace:
			current = a.v.Texts
		}
		if res.Stop() {
			return res
		}
	}
	res.Texts = current
	return res
}

func (res *Result) add(s Spec, verdict string) {
	res.Outcomes = append(res.Outcomes, Outcome{Guardrail: s.ID, Verdict: verdict})
}

func (res *Result) fail(s Spec, err error) {
	var f Failure
	if !errors.As(err, &f) {
		f = FailOther
	}
	res.Outcomes = append(res.Outcomes, Outcome{Guardrail: s.ID, Verdict: VerdictFailed, Reason: f})
	if s.Check.Mode == ModeAct && s.Check.OnError != OnErrorAllow {
		res.Failed = true
	}
}

// one asks one check, within its time limit, and checks the shape of what it
// says. A cancelled call returns context.Canceled.
func (r *Runner) one(ctx context.Context, s Spec, dir Direction, texts []string) answer {
	if s.Broken != "" {
		return answer{err: s.Broken}
	}
	c, err := r.checker(s)
	if err != nil {
		var f Failure
		if !errors.As(err, &f) {
			f = FailSettings
		}
		return answer{err: f}
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(s.Check.TimeoutMS)*time.Millisecond)
	defer cancel()
	v, err := c.Check(cctx, Request{Guardrail: s.Name, Direction: dir, Texts: slices.Clone(texts)})
	switch {
	case ctx.Err() != nil && (err != nil || cctx.Err() != nil):
		return answer{err: context.Canceled}
	case errors.Is(cctx.Err(), context.DeadlineExceeded):
		return answer{err: FailTimeout}
	case err != nil:
		return answer{err: err}
	}
	kind, _ := Lookup(s.Check.Kind)
	switch v.Action {
	case Allow, Block:
		v.Texts = nil
	case Replace:
		if !kind.CanHide || len(v.Texts) != len(texts) {
			return answer{err: FailAnswer}
		}
		if slices.Equal(v.Texts, texts) {
			v = Verdict{Action: Allow}
		}
	default:
		return answer{err: FailAnswer}
	}
	return answer{v: v}
}

// TransportError turns the error of an HTTP call into a fixed phrase: its own
// text names the address.
func TransportError(err error) Failure {
	var f Failure
	switch {
	case errors.As(err, &f):
		return f
	case errors.Is(err, netguard.ErrBlocked):
		return FailAddress
	case errors.Is(err, context.DeadlineExceeded):
		return FailTimeout
	}
	return FailUnreachable
}

// ResponseFailure is StatusFailure for a service that has a credential: it
// says when that was refused or the service is busy.
func ResponseFailure(status int) Failure {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return FailCredentials
	case http.StatusTooManyRequests:
		return FailBusy
	}
	return StatusFailure(status)
}

// StatusFailure is the failure of a reply with an unexpected HTTP status.
func StatusFailure(status int) Failure {
	return Failure("answered with HTTP " + strconv.Itoa(status))
}

// HostOf is the host of a URL setting for a Receiver, without credentials.
func HostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}
