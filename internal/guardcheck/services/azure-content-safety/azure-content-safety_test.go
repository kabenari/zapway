package azurecontentsafety_test

import (
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/guardcheck"
	_ "github.com/zapway/zapway/internal/guardcheck/services/azure-content-safety"
	"github.com/zapway/zapway/internal/guardcheck/servicetest"
)

const id = "azure-content-safety"

func TestService(t *testing.T) { servicetest.Run(t, id) }

const calm = `{"categoriesAnalysis":[{"category":"Hate","severity":0},{"category":"SelfHarm","severity":0},` +
	`{"category":"Sexual","severity":0},{"category":"Violence","severity":0}]}`

// fake answers both calls; a text holding ATTACK is a prompt attack and one
// holding HARM is violent.
func fake(r servicetest.Request) (int, string) {
	body, _ := r.Body.(map[string]any)
	if strings.Contains(r.URL, "shieldPrompt") {
		prompt, _ := body["userPrompt"].(string)
		if strings.Contains(prompt, "ATTACK") {
			return 200, `{"userPromptAnalysis":{"attackDetected":true}}`
		}
		return 200, `{"userPromptAnalysis":{"attackDetected":false}}`
	}
	text, _ := body["text"].(string)
	if strings.Contains(text, "HARM") {
		return 200, `{"categoriesAnalysis":[{"category":"Violence","severity":6}]}`
	}
	return 200, calm
}

func TestShieldAndSplit(t *testing.T) {
	s := servicetest.Load(t)
	long := strings.Repeat("é", 9_990) + "ATTACK" + strings.Repeat("é", 20_000)
	for name, tc := range map[string]struct {
		text, shield string
		dir          guardcheck.Direction
		want         guardcheck.Action
		calls        int
	}{
		"attack":               {"ATTACK", "yes", guardcheck.DirRequest, guardcheck.Block, 2},
		"attack, shields off":  {"ATTACK", "no", guardcheck.DirRequest, guardcheck.Allow, 1},
		"attack in a reply":    {"ATTACK", "yes", guardcheck.DirReply, guardcheck.Allow, 1},
		"harm stops the rest":  {"HARM", "yes", guardcheck.DirRequest, guardcheck.Block, 1},
		"long text, every cut": {strings.Repeat("é", 25_000), "no", guardcheck.DirRequest, guardcheck.Allow, 3},
		"long, across the cut": {long, "yes", guardcheck.DirRequest, guardcheck.Block, 0},
	} {
		svc := servicetest.NewService(t, fake)
		c := svc.Checker(t, id, map[string]string{"endpoint": s.Settings["endpoint"], "shield": tc.shield}, s.Secrets)
		v, err := c.Check(t.Context(), guardcheck.Request{Direction: tc.dir, Texts: []string{tc.text}})
		if err != nil || v.Action != tc.want || v.Texts != nil {
			t.Errorf("%s: %q, %v", name, v.Action, err)
		}
		asked := svc.Requests()
		if tc.calls != 0 && len(asked) != tc.calls {
			t.Errorf("%s: %d calls, want %d", name, len(asked), tc.calls)
		}
		for _, r := range asked {
			body, _ := r.Body.(map[string]any)
			for _, key := range []string{"text", "userPrompt"} {
				if part, _ := body[key].(string); len([]rune(part)) > 10_000 {
					t.Errorf("%s: a part of %d characters", name, len([]rune(part)))
				}
			}
		}
	}
}
