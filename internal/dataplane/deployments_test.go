package dataplane

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

// deploymentName publishes "gpt-5.6" as a round robin over targets, the shape
// the admin API writes for a model deployment.
func deploymentName(e *env, targets string) {
	e.setAlias("gpt-5.6", e.setConfig("model: gpt-5.6", `{"strategy":{"mode":"roundrobin"},"targets":[`+targets+`]}`))
}

func deploymentEnv(t *testing.T) *env {
	t.Helper()
	e, _ := newChatEnv(t, okChat, envOpts{})
	return e
}

// call sends one request for gpt-5.6 and returns the status and body.
func callName(e *env, url func() *reply) (int, string) {
	resp := url()
	return resp.StatusCode, readAll(e.t, resp.Body)
}

func TestDeploymentsRotateByWeight(t *testing.T) {
	e := deploymentEnv(t)
	a, b, c := e.addUpstream("a", okChat), e.addUpstream("b", okChat), e.addUpstream("c", okChat)
	deploymentName(e, `{"model":"a/m","weight":2},{"model":"b/m"},{"model":"c/m"}`)
	srv := e.server()
	for range 400 {
		if code, body := callName(e, func() *reply { return e.do(srv, chatBody("gpt-5.6", "")) }); code != 200 {
			t.Fatalf("status %d %s", code, body)
		}
	}
	if a.calls.Load() != 200 || b.calls.Load() != 100 || c.calls.Load() != 100 {
		t.Errorf("calls = %d/%d/%d, want 200/100/100", a.calls.Load(), b.calls.Load(), c.calls.Load())
	}
}

func TestSingleDeploymentNeedsNoWeight(t *testing.T) {
	e := deploymentEnv(t)
	up := e.addUpstream("a", okChat)
	deploymentName(e, `{"model":"a/m"}`)
	srv := e.server()
	// A failure rests it, but it is the only one, so it is still called.
	for range 2 {
		if code, body := callName(e, func() *reply { return e.do(srv, chatBody("gpt-5.6", "")) }); code != 200 {
			t.Fatalf("status %d %s", code, body)
		}
	}
	if up.calls.Load() != 2 {
		t.Errorf("calls = %d", up.calls.Load())
	}
}

func TestDeploymentFailsOverBeforeFirstByte(t *testing.T) {
	for _, code := range []int{429, 500, 503} {
		for _, stream := range []bool{false, true} {
			e := deploymentEnv(t)
			okHandler, extra := http.HandlerFunc(okChat), ""
			if stream {
				okHandler, extra = streamOK, `"stream":true`
			}
			bad := e.addUpstream("a", failWith(code))
			good := e.addUpstream("b", okHandler)
			deploymentName(e, `{"model":"a/m"},{"model":"b/m"}`)
			srv := e.server()
			for range 4 {
				resp := e.do(srv, chatBody("gpt-5.6", extra))
				body := readAll(t, resp.Body)
				if resp.StatusCode != 200 || resp.Header.Get("x-gw-provider") != "b" || strings.Contains(body, `"error"`) {
					t.Fatalf("%d stream=%v: status %d %s", code, stream, resp.StatusCode, body)
				}
			}
			// The failed one rests after its first failure.
			if bad.calls.Load() != 1 || good.calls.Load() != 4 {
				t.Errorf("%d stream=%v: calls a=%d b=%d, want 1 and 4", code, stream, bad.calls.Load(), good.calls.Load())
			}
		}
	}
}

func TestDeploymentNoFailoverAfterFirstByte(t *testing.T) {
	e := deploymentEnv(t)
	a := e.addUpstream("a", func(w http.ResponseWriter, _ *http.Request) {
		sseFrames(w, roleChunk, chunkJSON("one"))
		panic(http.ErrAbortHandler)
	})
	b := e.addUpstream("b", streamOK)
	deploymentName(e, `{"model":"a/m"},{"model":"b/m"}`)
	resp := e.do(e.server(), chatBody("gpt-5.6", `"stream":true`))
	body := readAll(t, resp.Body)
	if !strings.Contains(body, "one") || !strings.Contains(body, `"error"`) || strings.Contains(body, "[DONE]") {
		t.Errorf("want the chunk and one error frame: %s", body)
	}
	if a.calls.Load() != 1 || b.calls.Load() != 0 {
		t.Errorf("calls a=%d b=%d", a.calls.Load(), b.calls.Load())
	}
}

func TestDeploymentsMixProviderTypes(t *testing.T) {
	e := deploymentEnv(t)
	compat := e.addUpstream("a", okChat)
	native := addNative(e, "claude", "anthropic", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, messageReply)
	})
	deploymentName(e, `{"model":"a/m"},{"model":"claude/m"}`)
	srv := e.server()
	for range 4 {
		if code, body := callName(e, func() *reply { return e.do(srv, chatBody("gpt-5.6", `"max_tokens":32`)) }); code != 200 {
			t.Fatalf("status %d %s", code, body)
		}
	}
	if compat.calls.Load() != 2 || native.calls.Load() != 2 {
		t.Errorf("calls openai-compatible=%d anthropic=%d, want 2 and 2", compat.calls.Load(), native.calls.Load())
	}
}

func TestDeploymentDeny(t *testing.T) {
	e := deploymentEnv(t)
	a := e.addUpstream("a", okChat)
	b := e.addUpstream("b", failWith(503))
	deploymentName(e, `{"model":"a/m"},{"model":"b/m"}`)
	// Denied deployments are never used, not even as the failover.
	e.setPolicy(store.ScopeKey, e.keyID, `{"deny":["a/*"]}`)
	srv := e.server()
	for range 3 {
		if code, _ := callName(e, func() *reply { return e.do(srv, chatBody("gpt-5.6", "")) }); code == 200 {
			t.Fatal("served by a denied deployment")
		}
	}
	if a.calls.Load() != 0 || b.calls.Load() != 3 {
		t.Errorf("calls a=%d b=%d", a.calls.Load(), b.calls.Load())
	}
	e.setPolicy(store.ScopeKey, e.keyID, `{"deny":["a/*","b/*"]}`)
	if code, body := callName(e, func() *reply { return e.do(srv, chatBody("gpt-5.6", "")) }); code != 403 || !strings.Contains(body, "model_denied") {
		t.Errorf("status %d %s, want 403 model_denied", code, body)
	}
	// The allow list checks the public name only (D5).
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["gpt-5.6"]}`)
	if code, body := callName(e, func() *reply { return e.do(srv, chatBody("gpt-5.6", "")) }); code != 200 {
		t.Errorf("status %d %s", code, body)
	}
}
