package modelarmor_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/guardcheck"
	_ "github.com/zapway/zapway/internal/guardcheck/services/model-armor"
	"github.com/zapway/zapway/internal/guardcheck/servicetest"
)

const id = "model-armor"

// serviceAccount makes a key file with a fresh private key, so none is kept in
// the repository.
func serviceAccount(t *testing.T, tokenURI string) map[string]string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "made-up@made-up-project.iam.gserviceaccount.com", "token_uri": tokenURI,
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"service_account_json": string(blob)}
}

const tokenURI = "https://oauth2.googleapis.com/token" //nolint:gosec // G101: a public endpoint, not a credential

func TestService(t *testing.T) { servicetest.Run(t, id, serviceAccount(t, tokenURI)) }

// TestToken: a refused key is reported as such, one token serves many checks,
// and replies go to the other method.
func TestToken(t *testing.T) {
	s := servicetest.Load(t)
	secrets := serviceAccount(t, tokenURI)
	var status atomic.Int32
	svc := servicetest.NewService(t, func(r servicetest.Request) (int, string) {
		if strings.HasSuffix(r.URL, "/token") {
			return int(status.Load()), string(s.Setup["/token"])
		}
		return 200, `{"sanitizationResult":{"filterMatchState":"NO_MATCH_FOUND","invocationResult":"SUCCESS"}}`
	})
	c := svc.Checker(t, id, s.Settings, secrets)
	req := guardcheck.Request{Direction: guardcheck.DirReply, Texts: []string{"one", "two"}}
	for code, want := range map[int]guardcheck.Failure{400: guardcheck.FailCredentials, 401: guardcheck.FailCredentials,
		429: guardcheck.FailBusy, 500: guardcheck.StatusFailure(500)} {
		status.Store(int32(code)) //nolint:gosec // G115: an HTTP status
		if _, err := c.Check(t.Context(), req); !errors.Is(err, want) {
			t.Errorf("token %d: %v, want %q", code, err, want)
		}
	}
	// A token endpoint that never answers is cut off with the check.
	status.Store(0)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.Check(ctx, req); !errors.Is(err, guardcheck.FailTimeout) {
		t.Errorf("token hangs: %v", err)
	}
	status.Store(200)
	for range 3 {
		if v, err := c.Check(t.Context(), req); err != nil || v.Action != guardcheck.Allow {
			t.Fatalf("Check = %q, %v", v.Action, err)
		}
	}
	tokens, replies := 0, 0
	for _, r := range svc.Requests() {
		switch {
		case strings.HasSuffix(r.URL, "/token"):
			tokens++
		case strings.HasSuffix(r.URL, "/templates/made-up-template:sanitizeModelResponse"):
			replies++
		}
	}
	if tokens != 6 || replies != 6 {
		t.Errorf("token calls = %d, reply checks = %d; want 6 and 6", tokens, replies)
	}
}

// TestFilterResults: the list of the guide and the map of the clients read the
// same, and only sensitive data alone is replaced.
func TestFilterResults(t *testing.T) {
	const sdp = `{"sdpFilterResult":{"deidentifyResult":{"matchState":"MATCH_FOUND","data":{"text":"hidden"}}}}`
	const inspect = `{"sdpFilterResult":{"inspectResult":{"matchState":"MATCH_FOUND"}}}`
	const rai = `{"raiFilterResult":{"matchState":"MATCH_FOUND"}}`
	const quiet = `{"raiFilterResult":{"matchState":"NO_MATCH_FOUND"}}`
	reply := func(state, invocation, filters string) string {
		return `{"sanitizationResult":{"filterMatchState":"` + state + `","invocationResult":"` + invocation + `","filterResults":` + filters + `}}`
	}
	s := servicetest.Load(t)
	secrets := serviceAccount(t, tokenURI)
	for name, tc := range map[string]struct {
		body string
		want guardcheck.Action
	}{
		"list, data only":      {reply("MATCH_FOUND", "SUCCESS", "["+quiet+","+sdp+"]"), guardcheck.Replace},
		"map, data only":       {reply("MATCH_FOUND", "SUCCESS", `{"rai":`+quiet+`,"sdp":`+sdp+`}`), guardcheck.Replace},
		"list, data and rai":   {reply("MATCH_FOUND", "SUCCESS", "["+rai+","+sdp+"]"), guardcheck.Block},
		"map, data and rai":    {reply("MATCH_FOUND", "SUCCESS", `{"rai":`+rai+`,"sdp":`+sdp+`}`), guardcheck.Block},
		"found, not rewritten": {reply("MATCH_FOUND", "SUCCESS", "["+inspect+"]"), guardcheck.Block},
		"no filter named":      {reply("MATCH_FOUND", "SUCCESS", "[]"), guardcheck.Block},
		"filters unreadable":   {reply("MATCH_FOUND", "SUCCESS", `"x"`), guardcheck.Block},
		"partial":              {reply("NO_MATCH_FOUND", "PARTIAL", "[]"), ""},
		"failure":              {reply("NO_MATCH_FOUND", "FAILURE", "[]"), ""},
		"unknown state":        {reply("FILTER_MATCH_STATE_UNSPECIFIED", "SUCCESS", "[]"), ""},
	} {
		svc := servicetest.NewService(t, func(r servicetest.Request) (int, string) {
			if strings.HasSuffix(r.URL, "/token") {
				return 200, string(s.Setup["/token"])
			}
			return 200, tc.body
		})
		v, err := svc.Checker(t, id, s.Settings, secrets).Check(t.Context(), guardcheck.Request{Direction: guardcheck.DirRequest, Texts: []string{"text"}})
		if v.Action != tc.want || (tc.want == "") != (err != nil) || tc.want == guardcheck.Replace && !slices.Equal(v.Texts, []string{"hidden"}) {
			t.Errorf("%s: %q %q, %v", name, v.Action, v.Texts, err)
		}
	}
}

// TestSettings: nothing that is not an id reaches the address, and only a
// service account key of Google's token endpoint is taken.
func TestSettings(t *testing.T) {
	kind, _ := guardcheck.Lookup(id)
	good := serviceAccount(t, tokenURI)
	env := servicetest.NewService(t, nil).Env()
	try := func(name, value string, secrets map[string]string) {
		t.Helper()
		settings := map[string]string{"project": "made-up-project", "location": "us-central1", "template": "made-up-template"}
		if name != "" {
			settings[name] = value
		}
		if _, err := kind.New(guardcheck.Config{Settings: settings, Secrets: secrets, Env: env}); err == nil {
			t.Errorf("New(%s=%q) accepted", name, value)
		} else if strings.Contains(err.Error(), "BEGIN") || strings.Contains(err.Error(), "made-up@") {
			t.Errorf("the error holds the key: %v", err)
		}
	}
	for name, values := range map[string][]string{
		"project":  {"", "a/b", "p.example", "made-up/../x"},
		"location": {"", "us-central1.example.com", "us/x", "evil.test#", "us@host"},
		"template": {"", "a/b", "a:b", "a?b", ".."},
	} {
		for _, v := range values {
			try(name, v, good)
		}
	}
	for _, secrets := range []map[string]string{
		serviceAccount(t, "https://example.com/token"), serviceAccount(t, ""),
		{"service_account_json": `{"type":"external_account","token_uri":"` + tokenURI + `"}`},
		{"service_account_json": strings.Replace(good["service_account_json"], "BEGIN", "BEGAN", 1)},
		{},
	} {
		try("", "", secrets)
	}
}
