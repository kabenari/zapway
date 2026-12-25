package dataplane

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/telemetry"
)

// Secrets of the pool tests. They must never appear in logs or events.
const (
	secretA = "sk-pool-test-key-a-0001" //nolint:gosec // fake test secret
	secretB = "sk-pool-test-key-b-0002" //nolint:gosec // fake test secret
)

// keyedUpstream answers by the bearer secret: a secret in limited gets 429 with
// Retry-After 30, one in rejected gets 401, any other gets okChat. The set
// can change between requests.
type keyedUpstream struct {
	mu       sync.Mutex
	limited  map[string]bool
	rejected map[string]bool
	stream   func(w http.ResponseWriter, secret string) bool // optional: handles the request when it returns true
}

func newKeyedUpstream() *keyedUpstream {
	return &keyedUpstream{limited: map[string]bool{}, rejected: map[string]bool{}}
}

func (k *keyedUpstream) set(m map[string]bool, secret string, on bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	m[secret] = on
}

func (k *keyedUpstream) handle(w http.ResponseWriter, r *http.Request) {
	secret := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	k.mu.Lock()
	limited, rejected, stream := k.limited[secret], k.rejected[secret], k.stream
	k.mu.Unlock()
	switch {
	case limited:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit_error"}}`)
	case rejected:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"bad key","type":"invalid_request_error"}}`)
	case stream != nil && stream(w, secret):
	case strings.Contains(r.Header.Get("Accept"), "text/event-stream"):
		streamOK(w, r)
	default:
		okChat(w, r)
	}
}

// poolEnv is an env with provider "pool" (model "pool/m") and one credential
// per weight, secrets secretA, secretB, ... in that order, on a shared clock.
type poolEnv struct {
	*env
	up  *upstreamRecorder
	ku  *keyedUpstream
	clk *stepClock
	ids map[string]string // secret -> credential id
}

func newPoolEnv(t *testing.T, secretsAndWeights ...any) *poolEnv {
	t.Helper()
	clk := newStepClock()
	e, _ := newChatEnv(t, okChat, envOpts{now: clk.Now})
	ku := newKeyedUpstream()
	up := e.addUpstream("pool", ku.handle)
	pe := &poolEnv{env: e, up: up, ku: ku, clk: clk, ids: map[string]string{}}
	for i := 0; i+1 < len(secretsAndWeights); i += 2 {
		s, w := secretsAndWeights[i].(string), secretsAndWeights[i+1].(int)
		pe.ids[s] = e.addCredential("pool", "label-"+s[len(s)-4:], s, w)
	}
	return pe
}

// call sends one non-stream request to pool/m and returns the status, the body
// and the secret the upstream saw for it ("" when it saw none).
func (pe *poolEnv) call(srv *httptest.Server, extra ...string) (int, string, string) {
	pe.t.Helper()
	return pe.callBody(srv, chatBody("pool/m", ""), extra...)
}

func (pe *poolEnv) callBody(srv *httptest.Server, body string, hdr ...string) (int, string, string) {
	pe.t.Helper()
	before := pe.up.calls.Load()
	resp := pe.do(srv, body, hdr...)
	out := readAll(pe.t, resp.Body)
	if pe.up.calls.Load() == before {
		return resp.StatusCode, out, ""
	}
	return resp.StatusCode, out, strings.TrimPrefix(pe.up.lastAuth(), "Bearer ")
}

// seen returns the secrets the upstream was called with, in order.
func (pe *poolEnv) seen() []string {
	pe.up.mu.Lock()
	defer pe.up.mu.Unlock()
	out := make([]string, len(pe.up.auths))
	for i, a := range pe.up.auths {
		out[i] = strings.TrimPrefix(a, "Bearer ")
	}
	return out
}

func count(list []string, s string) int {
	n := 0
	for _, x := range list {
		if x == s {
			n++
		}
	}
	return n
}

func TestCredPoolSplitsTrafficByWeight(t *testing.T) {
	pe := newPoolEnv(t, secretA, 3, secretB, 1)
	srv := pe.server()
	for i := range 40 {
		if status, body, _ := pe.call(srv); status != 200 {
			t.Fatalf("request %d: status %d %s", i, status, body)
		}
	}
	seen := pe.seen()
	if a, b := count(seen, secretA), count(seen, secretB); a != 30 || b != 10 {
		t.Fatalf("upstream saw %d on key-a and %d on key-b, want 30 and 10", a, b)
	}
}

// TestCredPool429ShiftsTrafficToOtherKey is the WI-17 "done when" test: a 429
// on one key shifts traffic to the other until the cooldown ends.
func TestCredPool429ShiftsTrafficToOtherKey(t *testing.T) {
	pe := newPoolEnv(t, secretA, 1, secretB, 1)
	srv := pe.server()
	pe.ku.set(pe.ku.limited, secretA, true)

	// 1. Requests alternate, so one of the first two lands on key-a and is
	// rate-limited; the client sees that 429 with the provider's Retry-After.
	var limited bool
	for range 2 {
		resp := pe.do(srv, chatBody("pool/m", ""))
		body := readAll(t, resp.Body)
		if strings.TrimPrefix(pe.up.lastAuth(), "Bearer ") != secretA {
			if resp.StatusCode != 200 {
				t.Fatalf("key-b request: status %d %s", resp.StatusCode, body)
			}
			continue
		}
		limited = true
		if resp.StatusCode != 429 || errCode(t, body) != "upstream_rate_limited" {
			t.Fatalf("key-a request: status %d body %s, want 429 upstream_rate_limited", resp.StatusCode, body)
		}
		if got := resp.Header.Get("Retry-After"); got != "30" {
			t.Errorf("Retry-After = %q, want 30", got)
		}
		break
	}
	if !limited {
		t.Fatal("no request reached key-a")
	}

	// 2. While key-a cools down, every request goes out on key-b and succeeds.
	aBefore := count(pe.seen(), secretA)
	for i := range 20 {
		status, body, secret := pe.call(srv)
		if status != 200 || secret != secretB {
			t.Fatalf("request %d during cooldown: status %d secret %q body %s, want 200 on key-b", i, status, secret, body)
		}
	}
	if got := count(pe.seen(), secretA); got != aBefore {
		t.Fatalf("key-a received %d calls during its cooldown", got-aBefore)
	}

	// 3. After the cooldown (30s from Retry-After) key-a takes traffic again.
	pe.ku.set(pe.ku.limited, secretA, false)
	pe.clk.Advance(30 * time.Second)
	for i := range 10 {
		if status, body, _ := pe.call(srv); status != 200 {
			t.Fatalf("request %d after cooldown: status %d %s", i, status, body)
		}
	}
	after := pe.seen()[aBefore+20:]
	if count(after, secretA) == 0 || count(after, secretB) == 0 {
		t.Fatalf("after the cooldown both keys should serve traffic, saw %v", after)
	}
}

func TestCredPool429RetryOnSameLeafFailsOverWithinOneRequest(t *testing.T) {
	pe := newPoolEnv(t, secretA, 1, secretB, 1)
	pe.setAlias("team-default", pe.setConfig("cfg", `{"model":"pool/m","retry":{"attempts":1,"on_status_codes":[429],"backoff":"none","delay_ms":1,"max_delay_ms":1}}`)) // the router waits max(Retry-After capped at max_delay_ms); keep it ~0
	srv := pe.server()
	pe.ku.set(pe.ku.limited, secretA, true)

	// Requests alternate between the keys, so within two requests one starts on key-a.
	for i := range 2 {
		before := len(pe.seen())
		status, body, _ := pe.callBody(srv, chatBody("team-default", ""))
		ev := pe.events.next(t)
		if status != 200 {
			t.Fatalf("request %d: status %d %s, want 200", i, status, body)
		}
		got := pe.seen()[before:]
		if len(got) == 1 && got[0] == secretB {
			continue // this request started on key-b
		}
		if len(got) != 2 || got[0] != secretA || got[1] != secretB {
			t.Fatalf("upstream calls = %v, want [key-a key-b]", got)
		}
		if ev.Attempts != 2 || ev.Outcome != telemetry.OutcomeOK {
			t.Errorf("attempts=%d outcome=%s, want 2 and ok", ev.Attempts, ev.Outcome)
		}
		return
	}
	t.Fatal("no request started on key-a")
}

func TestCredPoolAuthErrorCoolsKey(t *testing.T) {
	pe := newPoolEnv(t, secretA, 1, secretB, 1)
	srv := pe.server()
	pe.ku.set(pe.ku.rejected, secretA, true)

	var hit bool
	for range 2 {
		status, _, secret := pe.call(srv)
		if secret == secretA {
			hit = true
			if status == 200 {
				t.Fatalf("a rejected key returned 200")
			}
			break
		}
	}
	if !hit {
		t.Fatal("no request reached key-a")
	}
	aBefore := count(pe.seen(), secretA)
	for i := range 20 {
		if status, body, secret := pe.call(srv); status != 200 || secret != secretB {
			t.Fatalf("request %d: status %d secret %q body %s, want 200 on key-b", i, status, secret, body)
		}
	}
	if count(pe.seen(), secretA) != aBefore {
		t.Fatal("key-a was used during its auth cooldown")
	}

	pe.ku.set(pe.ku.rejected, secretA, false)
	pe.clk.Advance(4 * time.Minute)
	for range 4 {
		pe.call(srv)
	}
	if count(pe.seen(), secretA) != aBefore {
		t.Fatal("key-a came back before AuthCooldown (5m) ended")
	}
	pe.clk.Advance(time.Minute)
	for range 4 {
		pe.call(srv)
	}
	if count(pe.seen(), secretA) == aBefore {
		t.Fatal("key-a did not return after AuthCooldown")
	}
}

func TestCredPoolSingleKeyProviderKeepsForwardingAfter429(t *testing.T) {
	pe := newPoolEnv(t, secretA, 1)
	srv := pe.server()
	pe.ku.set(pe.ku.limited, secretA, true)

	for i := range 3 {
		status, body, secret := pe.call(srv)
		if status != 429 || secret != secretA {
			t.Fatalf("request %d: status %d secret %q body %s, want the upstream's 429 on key-a", i, status, secret, body)
		}
	}
	if got := pe.up.calls.Load(); got != 3 {
		t.Fatalf("upstream calls = %d, want 3: the pool must fail open, not reject locally", got)
	}
}

func TestCredPoolKeepsSecretsOutOfLogsAndEvents(t *testing.T) {
	pe := newPoolEnv(t, secretA, 1, secretB, 1)
	srv := pe.server()
	pe.ku.set(pe.ku.limited, secretA, true)

	var ev telemetry.Event
	for range 2 {
		_, _, secret := pe.call(srv)
		e := pe.events.next(t)
		if secret == secretA {
			ev = e
			break
		}
	}
	logs := pe.logs.String()
	if !strings.Contains(logs, "credential cooling down") || !strings.Contains(logs, pe.ids[secretA]) {
		t.Fatalf("expected a cooldown log line naming the credential id, logs:\n%s", logs)
	}
	for _, s := range []string{secretA, secretB, providerSecret} {
		if strings.Contains(logs, s) {
			t.Errorf("logs contain secret %q", s)
		}
		if strings.Contains(fmt.Sprintf("%+v", ev), s) {
			t.Errorf("usage event contains secret %q", s)
		}
	}
}

func TestCredPoolStreamOpen429CoolsKey(t *testing.T) {
	pe := newPoolEnv(t, secretA, 1, secretB, 1)
	srv := pe.server()
	pe.ku.set(pe.ku.limited, secretA, true)
	body := chatBody("pool/m", `"stream":true`)

	var hit bool
	for range 2 {
		_, _, secret := pe.callBody(srv, body, "Accept", "text/event-stream")
		if secret == secretA {
			hit = true
			break
		}
	}
	if !hit {
		t.Fatal("no stream request reached key-a")
	}
	aBefore := count(pe.seen(), secretA)
	for i := range 10 {
		status, out, secret := pe.callBody(srv, body, "Accept", "text/event-stream")
		if status != 200 || secret != secretB || !strings.Contains(out, "[DONE]") {
			t.Fatalf("stream %d: status %d secret %q body %s, want a complete stream on key-b", i, status, secret, out)
		}
	}
	if count(pe.seen(), secretA) != aBefore {
		t.Fatal("key-a was used while cooling after a stream-open 429")
	}
}

func TestCredPoolMidStreamErrorDoesNotCool(t *testing.T) {
	pe := newPoolEnv(t, secretA, 1, secretB, 1)
	srv := pe.server()
	pe.ku.stream = func(w http.ResponseWriter, secret string) bool {
		if secret != secretA {
			return false
		}
		sseFrames(w, roleChunk, chunkJSON("one"))
		panic(http.ErrAbortHandler) // the connection dies mid-stream
	}
	body := chatBody("pool/m", `"stream":true`)

	for range 10 {
		pe.callBody(srv, body, "Accept", "text/event-stream")
	}
	// A mid-stream failure is not reported to the pool, so key-a stays in
	// rotation and keeps its half of the traffic.
	if a, b := count(pe.seen(), secretA), count(pe.seen(), secretB); a != 5 || b != 5 {
		t.Fatalf("key-a served %d and key-b %d of 10 streams, want 5 each", a, b)
	}
}
