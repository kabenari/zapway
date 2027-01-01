package presidio_test

import (
	"slices"
	"testing"

	"github.com/zapway/zapway/internal/guardcheck"
	_ "github.com/zapway/zapway/internal/guardcheck/services/presidio"
	"github.com/zapway/zapway/internal/guardcheck/servicetest"
)

const id = "presidio"

func TestService(t *testing.T) { servicetest.Run(t, id) }

// TestOffsets: offsets count code points, overlapping findings become one mask,
// and one outside the text is a failure.
func TestOffsets(t *testing.T) {
	const text = "🙂🙂 jane@example.com é"
	s := servicetest.Load(t)
	for name, tc := range map[string]struct {
		body, want string
	}{
		"after emoji": {`[[{"entity_type":"EMAIL_ADDRESS","start":3,"end":19}]]`, "🙂🙂 <EMAIL_ADDRESS> é"},
		"overlapping": {`[[{"entity_type":"URL","start":8,"end":19},{"entity_type":"EMAIL_ADDRESS","start":3,"end":19},` +
			`{"entity_type":"PERSON","start":18,"end":21}]]`, "🙂🙂 <EMAIL_ADDRESS>"},
		"two apart":    {`[[{"entity_type":"A","start":0,"end":1},{"entity_type":"B","start":1,"end":2}]]`, "<A><B> jane@example.com é"},
		"past the end": {`[[{"entity_type":"EMAIL_ADDRESS","start":3,"end":22}]]`, ""},
		"backwards":    {`[[{"entity_type":"EMAIL_ADDRESS","start":5,"end":3}]]`, ""},
		"no offsets":   {`[[{"entity_type":"EMAIL_ADDRESS"}]]`, ""},
		"odd name":     {`[[{"entity_type":"service words","start":0,"end":1}]]`, ""},
		"null list":    {`[null]`, ""},
		"two lists":    {`[[],[]]`, ""},
	} {
		svc := servicetest.NewService(t, func(servicetest.Request) (int, string) { return 200, tc.body })
		v, err := svc.Checker(t, id, s.Settings, s.Secrets).Check(t.Context(), guardcheck.Request{Texts: []string{text}})
		switch {
		case tc.want == "" && err == nil:
			t.Errorf("%s: %q, want a failure", name, v.Action)
		case tc.want != "" && (err != nil || v.Action != guardcheck.Replace || !slices.Equal(v.Texts, []string{tc.want})):
			t.Errorf("%s: %q %q, %v", name, v.Action, v.Texts, err)
		}
	}
}

func TestSettings(t *testing.T) {
	kind, _ := guardcheck.Lookup(id)
	env := servicetest.NewService(t, nil).Env()
	for name, values := range map[string][]string{
		"analyzer_url": {"http://presidio.example.com", "https://u:p@presidio.example.com", "https://10.0.0.1", "ftp://x", ""},
		"entities":     {"email"},
		"score":        {"2", "x", "NaN"},
		"language":     {"en us"},
		"auth_header":  {"Host"},
	} {
		for _, v := range values {
			settings := map[string]string{"analyzer_url": "https://presidio.example.com", name: v}
			if _, err := kind.New(guardcheck.Config{Settings: settings, Env: env}); err == nil {
				t.Errorf("New(%s=%q) accepted", name, v)
			}
		}
	}
}
