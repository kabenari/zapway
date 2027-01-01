package bedrock_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/guardcheck"
	_ "github.com/zapway/zapway/internal/guardcheck/services/bedrock"
	"github.com/zapway/zapway/internal/guardcheck/servicetest"
)

const id = "bedrock"

func TestService(t *testing.T) { servicetest.Run(t, id) }

// TestActions: a block wins over hiding, hiding needs an output for each text,
// and the canned message is never used as text.
func TestActions(t *testing.T) {
	const anon = `{"sensitiveInformationPolicy":{"piiEntities":[{"action":"ANONYMIZED"}]}}`
	const blocked = `{"wordPolicy":{"customWords":[{"action":"BLOCKED"}]}}`
	reply := func(action, assessments, outputs string) string {
		return `{"action":"` + action + `","assessments":[` + assessments + `],"outputs":[` + outputs + `]}`
	}
	s := servicetest.Load(t)
	for name, tc := range map[string]struct {
		body  string
		want  guardcheck.Action
		texts []string
	}{
		"hidden":           {reply("GUARDRAIL_INTERVENED", anon, `{"text":"x"},{"text":"two"}`), guardcheck.Replace, []string{"x", "two"}},
		"one output short": {reply("GUARDRAIL_INTERVENED", anon, `{"text":"CANNED"}`), guardcheck.Block, nil},
		"output no text":   {reply("GUARDRAIL_INTERVENED", anon, `{"text":"x"},{}`), guardcheck.Block, nil},
		"block and hide":   {reply("GUARDRAIL_INTERVENED", anon+","+blocked, `{"text":"x"},{"text":"y"}`), guardcheck.Block, nil},
		"nothing said":     {reply("GUARDRAIL_INTERVENED", "", `{"text":"x"},{"text":"y"}`), guardcheck.Block, nil},
		"unknown action":   {reply("SOMETHING", "", ""), "", nil},
	} {
		svc := servicetest.NewService(t, func(servicetest.Request) (int, string) { return 200, tc.body })
		v, err := svc.Checker(t, id, s.Settings, s.Secrets).Check(t.Context(),
			guardcheck.Request{Direction: guardcheck.DirRequest, Texts: []string{"one", "two"}})
		if v.Action != tc.want || !slices.Equal(v.Texts, tc.texts) || (tc.want == "") != (err != nil) {
			t.Errorf("%s: %q %q, %v", name, v.Action, v.Texts, err)
		}
	}
}

// TestAddress: the region and id cannot change the host or leave their part of
// the path; an ARN is one escaped segment.
func TestAddress(t *testing.T) {
	s := servicetest.Load(t)
	svc := servicetest.NewService(t, func(servicetest.Request) (int, string) { return 200, `{"action":"NONE"}` })
	settings := map[string]string{"region": "us-gov-west-1", "version": "DRAFT",
		"guardrail_id": "arn:aws:bedrock:us-gov-west-1:123456789012:guardrail/abc123made"}
	if _, err := svc.Checker(t, id, settings, s.Secrets).Check(t.Context(), guardcheck.Request{Texts: []string{"one"}}); err != nil {
		t.Fatal(err)
	}
	want := "https://bedrock-runtime.us-gov-west-1.amazonaws.com/guardrail/" +
		"arn%3Aaws%3Abedrock%3Aus-gov-west-1%3A123456789012%3Aguardrail%2Fabc123made/version/DRAFT/apply"
	if got := svc.Requests()[0]; got.URL != want || !strings.Contains(got.Headers["Authorization"], "/us-gov-west-1/bedrock/") {
		t.Errorf("request = %s, %s", got.URL, got.Headers["Authorization"])
	}
	kind, _ := guardcheck.Lookup(id)
	for name, values := range map[string][]string{
		"region":       {"us-east-1.example.com", "us-east-1/x", "us-east-1@host", "example.com#", ""},
		"guardrail_id": {"a/b", "..", "a?b", "arn:aws:bedrock:us-east-1:1:guardrail/x", ""},
		"version":      {"1/x", "0", "draft", ""},
	} {
		for _, v := range values {
			bad := map[string]string{"region": "us-east-1", "guardrail_id": "abc", "version": "1", name: v}
			if _, err := kind.New(guardcheck.Config{Settings: bad, Secrets: s.Secrets, Env: svc.Env()}); err == nil {
				t.Errorf("New(%s=%q) accepted", name, v)
			}
		}
	}
}
