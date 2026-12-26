package alerts

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/netguard"
)

func env(kv ...string) func(string) string {
	m := map[string]string{}
	for p := range slices.Chunk(kv, 2) {
		m[p[0]] = p[len(p)-1]
	}
	return func(k string) string { return m[k] }
}

func loopbackGuard(t *testing.T) *netguard.Guard {
	t.Helper()
	g, err := netguard.New("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return g
}

var sample = Alert{Type: "budget_alert", Threshold: 80, Scope: "key", Name: "ci", Period: "daily", Text: "key <!channel> & co"}

func send(t *testing.T, s Sender) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return s.Send(ctx, sample)
}

func TestHTTPChannels(t *testing.T) {
	bodies := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/hook", http.StatusTemporaryRedirect)
			return
		}
		b, _ := io.ReadAll(r.Body)
		bodies <- r.URL.Path + " " + string(b)
	}))
	defer srv.Close()

	senders, err := FromEnv(env(EnvWebhookURL, srv.URL+"/hook", EnvSlackURL, srv.URL+"/slack"), loopbackGuard(t))
	if err != nil || len(senders) != 2 {
		t.Fatalf("FromEnv = %v, %v", senders, err)
	}
	for _, s := range senders {
		if err := send(t, s); err != nil {
			t.Fatalf("%s: %v", s.Name(), err)
		}
	}
	hook := <-bodies
	var got Alert
	if err := json.Unmarshal([]byte(strings.TrimPrefix(hook, "/hook ")), &got); err != nil || got.Threshold != 80 || got.Name != "ci" {
		t.Fatalf("webhook body = %s (%v)", hook, err)
	}
	var slack map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(<-bodies, "/slack ")), &slack); err != nil {
		t.Fatal(err)
	}
	if slack["text"] != "key &lt;!channel&gt; &amp; co" {
		t.Fatalf("slack text = %q", slack["text"])
	}

	moved, err := FromEnv(env(EnvWebhookURL, srv.URL+"/moved"), loopbackGuard(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := send(t, moved[0]); err == nil || len(bodies) != 0 {
		t.Fatalf("redirect was followed or not reported: %v", err)
	}
}

func TestTargetsAreGuardedAndNotEchoed(t *testing.T) {
	const token = "T000-secret-token"
	for name, getenv := range map[string]func(string) string{
		"metadata webhook": env(EnvWebhookURL, "http://169.254.169.254/"+token),
		"private slack":    env(EnvSlackURL, "http://10.0.0.1/"+token),
		"loopback smtp":    env(EnvSMTPAddr, "127.0.0.1:25", EnvEmailFrom, "gw@example.test", EnvEmailTo, "ops@example.test"),
		"bad scheme":       env(EnvWebhookURL, "file:///"+token),
		"unparsable":       env(EnvWebhookURL, "http://%zz/"+token),
		"password alone":   env(EnvSMTPAddr, "mail.example.test:587", EnvSMTPPassword, token, EnvEmailFrom, "gw@example.test", EnvEmailTo, "ops@example.test"),
		"no smtp address":  env(EnvEmailTo, "ops@example.test"),
		"no recipient":     env(EnvSMTPAddr, "mail.example.test:587", EnvEmailFrom, "gw@example.test"),
	} {
		_, err := FromEnv(getenv, nil)
		if err == nil || strings.Contains(err.Error(), token) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if s, err := FromEnv(env(), nil); err != nil || len(s) != 0 {
		t.Fatalf("FromEnv(empty) = %v, %v", s, err)
	}

	// A name that resolves to a private address is refused when dialled, and
	// the error does not repeat the URL.
	s, err := FromEnv(env(EnvWebhookURL, "http://localtest.invalid/"+token), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := send(t, s[0]); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("Send = %v", err)
	}
}

// fakeSMTP accepts one message without TLS and reports what it was given.
func fakeSMTP(t *testing.T) (addr string, got <-chan string) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	out := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		var log strings.Builder
		defer func() { out <- log.String() }()
		say := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
		say("220 fake")
		r, data := bufio.NewReader(conn), false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			log.WriteString(line)
			switch {
			case data:
				if line == ".\r\n" {
					data = false
					say("250 ok")
				}
			case strings.HasPrefix(line, "DATA"):
				data = true
				say("354 go")
			case strings.HasPrefix(line, "QUIT"):
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	return ln.Addr().String(), out
}

func TestEmail(t *testing.T) {
	addr, got := fakeSMTP(t)
	s, err := FromEnv(env(EnvSMTPAddr, addr, EnvEmailFrom, "zapway <gw@example.test>", EnvEmailTo, "a@example.test, b@example.test"), loopbackGuard(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := send(t, s[0]); err != nil {
		t.Fatal(err)
	}
	log := <-got
	for _, want := range []string{"MAIL FROM:<gw@example.test>", "RCPT TO:<a@example.test>", "RCPT TO:<b@example.test>",
		"Subject: zapway: daily budget at 80% (ci)", sample.Text} {
		if !strings.Contains(log, want) {
			t.Errorf("session lacks %q:\n%s", want, log)
		}
	}
}

func TestEmailPasswordNeedsTLS(t *testing.T) {
	addr, got := fakeSMTP(t)
	s, err := FromEnv(env(EnvSMTPAddr, addr, EnvSMTPUsername, "u", EnvSMTPPassword, "smtp-test-pw",
		EnvEmailFrom, "gw@example.test", EnvEmailTo, "a@example.test"), loopbackGuard(t))
	if err != nil {
		t.Fatal(err)
	}
	err = send(t, s[0])
	if err == nil || strings.Contains(err.Error(), "smtp-test-pw") {
		t.Fatalf("Send = %v", err)
	}
	if log := <-got; strings.Contains(log, "AUTH") {
		t.Fatalf("authentication was attempted:\n%s", log)
	}
}
