package lakera_test

import (
	"slices"
	"testing"

	"github.com/zapway/zapway/internal/guardcheck"
	_ "github.com/zapway/zapway/internal/guardcheck/services/lakera"
	"github.com/zapway/zapway/internal/guardcheck/servicetest"
)

const id = "lakera"

func TestService(t *testing.T) { servicetest.Run(t, id) }

// TestHide: spans are used only when the text there is the text named, in code
// points or bytes; anything located only in part blocks.
func TestHide(t *testing.T) {
	const text = "é🙂 jane@example.com"
	found := func(flagged, payload, breakdown string) string {
		return `{"flagged":` + flagged + `,"payload":[` + payload + `],"breakdown":[` + breakdown + `]}`
	}
	span := func(start, end string) string {
		return `{"start":` + start + `,"end":` + end + `,"text":"jane@example.com","detector_type":"pii/email"}`
	}
	const email = `{"detector_type":"pii/email","detected":true}`
	const attack = `{"detector_type":"prompt_attack","detected":true}`
	s := servicetest.Load(t)
	for name, tc := range map[string]struct {
		action, body string
		want         guardcheck.Action
		masked       string
	}{
		"code points":        {"hide", found("true", span("3", "19"), email), guardcheck.Replace, "é🙂 [PII_EMAIL]"},
		"bytes":              {"hide", found("true", span("7", "23"), email), guardcheck.Replace, "é🙂 [PII_EMAIL]"},
		"wrong place":        {"hide", found("true", span("0", "16"), email), guardcheck.Block, ""},
		"out of range":       {"hide", found("true", span("3", "99"), email), guardcheck.Block, ""},
		"one not located":    {"hide", found("true", span("3", "19"), email+","+attack), guardcheck.Block, ""},
		"nothing located":    {"hide", found("true", "", attack), guardcheck.Block, ""},
		"no breakdown":       {"hide", found("true", span("3", "19"), ""), guardcheck.Block, ""},
		"block setting":      {"block", found("true", span("3", "19"), email), guardcheck.Block, ""},
		"detect mode":        {"hide", found("false", span("3", "19"), email), guardcheck.Allow, ""},
		"flagged is missing": {"block", `{"breakdown":[]}`, "", ""},
	} {
		svc := servicetest.NewService(t, func(servicetest.Request) (int, string) { return 200, tc.body })
		c := svc.Checker(t, id, map[string]string{"action": tc.action}, s.Secrets)
		v, err := c.Check(t.Context(), guardcheck.Request{Direction: guardcheck.DirReply, Texts: []string{text}})
		var want []string
		if tc.masked != "" {
			want = []string{tc.masked}
		}
		if v.Action != tc.want || !slices.Equal(v.Texts, want) || (tc.want == "") != (err != nil) {
			t.Errorf("%s: %q %q, %v", name, v.Action, v.Texts, err)
		}
		r := svc.Requests()[0]
		messages, _ := r.Body.(map[string]any)["messages"].([]any)
		if r.URL != "https://api.lakera.ai/v2/guard" || len(messages) != 1 || messages[0].(map[string]any)["role"] != "assistant" {
			t.Errorf("%s: request = %s %v", name, r.URL, r.Body)
		}
	}
}

// TestEachText: each text is its own call, and one flagged text blocks them all.
func TestEachText(t *testing.T) {
	s := servicetest.Load(t)
	svc := servicetest.NewService(t, func(r servicetest.Request) (int, string) {
		messages, _ := r.Body.(map[string]any)["messages"].([]any)
		if messages[0].(map[string]any)["content"] == "f" {
			return 200, `{"flagged":true}`
		}
		return 200, `{"flagged":false}`
	})
	c := svc.Checker(t, id, map[string]string{}, s.Secrets)
	v, err := c.Check(t.Context(), guardcheck.Request{Texts: []string{"a", "b", "c", "d", "e", "g"}})
	if err != nil || v.Action != guardcheck.Allow || len(svc.Requests()) != 6 {
		t.Fatalf("Check = %q, %v after %d calls", v.Action, err, len(svc.Requests()))
	}
	if v, err = c.Check(t.Context(), guardcheck.Request{Texts: []string{"a", "b", "c", "d", "e", "f", "g"}}); err != nil || v.Action != guardcheck.Block {
		t.Fatalf("Check = %q, %v", v.Action, err)
	}
}
