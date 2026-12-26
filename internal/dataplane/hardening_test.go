package dataplane

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

const paidExtras = `"service_tier":"priority","web_search_options":{},"modalities":["text","audio"],"logprobs":true`

func sentFields(t *testing.T, up *upstreamRecorder) map[string]json.RawMessage {
	t.Helper()
	var sent map[string]json.RawMessage
	must(t, json.Unmarshal([]byte(up.lastBody()), &sent))
	return sent
}

func TestUnknownFieldsAreNotForwarded(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{})
	srv := e.server()
	body := chatBody("mock/gpt-test", paidExtras+`,"x_vendor":1`)

	send := func() string {
		t.Helper()
		resp := e.do(srv, body)
		if b := readAll(t, resp.Body); resp.StatusCode != 200 {
			t.Fatalf("status = %d, body %s", resp.StatusCode, b)
		}
		return resp.Header.Get(headerWarning)
	}
	names := []string{"service_tier", "web_search_options", "modalities", "x_vendor"}

	if w := send(); w != warnDropped {
		t.Errorf("warning = %q, want %q", w, warnDropped)
	}
	sent := sentFields(t, up)
	for _, k := range names {
		if _, ok := sent[k]; ok {
			t.Errorf("%s was forwarded", k)
		}
	}
	if _, ok := sent["logprobs"]; !ok {
		t.Error("logprobs, a known field, was dropped")
	}

	e.keyPolicy(`{"extra_fields":["x_vendor"]}`)
	send()
	sent = sentFields(t, up)
	if _, ok := sent["x_vendor"]; !ok {
		t.Error("permitted x_vendor was dropped")
	}
	if _, ok := sent["service_tier"]; ok {
		t.Error("service_tier was forwarded without permission")
	}

	e.keyPolicy(`{"extra_fields":["*"]}`)
	if w := send(); w != "" {
		t.Errorf("warning = %q with everything permitted", w)
	}
	sent = sentFields(t, up)
	for _, k := range names {
		if _, ok := sent[k]; !ok {
			t.Errorf("%s was dropped despite *", k)
		}
	}
}

func TestParallelLimit(t *testing.T) {
	started, finish := make(chan struct{}, 8), make(chan struct{})
	e, _ := newChatEnv(t, func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-finish
		okChat(w, r)
	}, envOpts{})
	e.keyPolicy(`{"rate_limits":{"rpm":0,"tpm":0,"max_parallel":1}}`)
	srv := e.server()
	body := chatBody("mock/gpt-test", "")

	first := make(chan int, 1)
	go func() {
		resp := e.do(srv, body)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		first <- resp.StatusCode
	}()
	<-started

	resp := e.do(srv, body)
	if b := readAll(t, resp.Body); resp.StatusCode != 429 || !strings.Contains(b, "rate_limit_exceeded") || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("over the limit: status %d, Retry-After %q, body %s", resp.StatusCode, resp.Header.Get("Retry-After"), b)
	}
	close(finish)
	if code := <-first; code != 200 {
		t.Fatalf("first request status = %d", code)
	}
	// The slot is free again once the first handler has returned.
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp = e.do(srv, body)
		_ = readAll(t, resp.Body)
		if resp.StatusCode == 200 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot never freed, status = %d", resp.StatusCode)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSlowRequestBodyIsCutOff(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{opts: Options{BodyReadTimeout: 200 * time.Millisecond}})
	srv := e.server()
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	must(t, err)
	defer func() { _ = conn.Close() }()
	must(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
	_, err = fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: gw\r\nAuthorization: Bearer %s\r\nContent-Length: 1000\r\n\r\n{\"model\":", e.token)
	must(t, err)

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	must(t, err)
	defer func() { _ = resp.Body.Close() }()
	body := readAll(t, resp.Body)
	if resp.StatusCode != http.StatusRequestTimeout || !strings.Contains(body, "request_timeout") {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	if up.lastBody() != "" {
		t.Error("the upstream was called")
	}
}

func TestLongStreamOutlivesBodyDeadline(t *testing.T) {
	const timeout = 200 * time.Millisecond
	e, _ := newChatEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		sseFrames(w, roleChunk)
		for range 4 {
			time.Sleep(timeout)
			writeFrames(w, chunkJSON("x"))
		}
		writeFrames(w, "[DONE]")
	}, envOpts{opts: Options{BodyReadTimeout: timeout}})
	resp := e.do(e.server(), chatBody("mock/gpt-test", `"stream":true`))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
}
