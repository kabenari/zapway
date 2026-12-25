package conformance

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
)

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fx.json")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func fixtureWithUpstream(upstream string) string {
	return `{"name":"fx","kind":"chat","request":{"model":"m","messages":[]},"upstream":{"status":200,` + upstream + `},"expect":{}}`
}

func TestUpstreamBodyBase64(t *testing.T) {
	payload := []byte{0x00, 0x01, 0xff, 'h', 'i'}
	enc := base64.StdEncoding.EncodeToString(payload)
	lf, err := LoadFixtureFile(writeTemp(t, fixtureWithUpstream(`"body_base64":"`+enc+`"`)))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := lf.Upstream.bytes(); string(got) != string(payload) {
		t.Fatalf("bytes() = %v, want %v", got, payload)
	}

	rs := newReplayServer(lf.Upstream)
	defer rs.Close()
	resp, err := http.Get(rs.URL) //nolint:noctx // loopback test server
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	if string(got) != string(payload) {
		t.Fatalf("server wrote %v, want %v", got, payload)
	}

	for name, up := range map[string]string{
		"with body":      `"body":{"a":1},"body_base64":"` + enc + `"`,
		"with body_text": `"body_text":"x","body_base64":"` + enc + `"`,
		"not base64":     `"body_base64":"!!!"`,
	} {
		if _, err := LoadFixtureFile(writeTemp(t, fixtureWithUpstream(up))); err == nil {
			t.Errorf("%s: want a validation error", name)
		}
	}
}

func TestScrubLintSeesDecodedBase64(t *testing.T) {
	enc := base64.StdEncoding.EncodeToString(append([]byte{0, 1, 2}, "header AKIAABCDEFGHIJKLMNOP trailer"...))
	lf, err := LoadFixtureFile(writeTemp(t, fixtureWithUpstream(`"body_base64":"`+enc+`"`)))
	if err != nil {
		t.Fatal(err)
	}
	if lint := ScrubLint(lf.Raw); len(lint) == 0 {
		t.Fatal("ScrubLint did not see the AWS key id inside the base64 payload")
	}
	clean := base64.StdEncoding.EncodeToString([]byte{0, 1, 2, 'o', 'k'})
	lf, err = LoadFixtureFile(writeTemp(t, fixtureWithUpstream(`"body_base64":"`+clean+`"`)))
	if err != nil {
		t.Fatal(err)
	}
	if lint := ScrubLint(lf.Raw); len(lint) != 0 {
		t.Fatalf("clean payload flagged: %v", lint)
	}
}

func TestCredentialMarkerAndLeakMarkers(t *testing.T) {
	s := Suite{}
	if s.credentialMarker() != SecretSentinel {
		t.Errorf("default marker = %q", s.credentialMarker())
	}
	s = Suite{Secret: "whole", CredentialMarker: "id-part", LeakMarkers: []string{"sak", "tok"}}
	if s.credentialMarker() != "id-part" {
		t.Errorf("marker = %q", s.credentialMarker())
	}
	if got := s.leakMarkers(); len(got) != 3 || got[0] != "whole" {
		t.Errorf("leakMarkers = %v", got)
	}

	rs := &replayServer{}
	rs.captured = []capturedRequest{{Header: http.Header{"Authorization": {"AWS4-HMAC-SHA256 Credential=id-part/20260101/x"}}}}
	out := &outcome{server: rs}
	if err := s.checkCredentialUsed(out); err != nil {
		t.Errorf("marker in header should pass: %v", err)
	}
	s2 := Suite{Secret: "whole", CredentialMarker: "other"}
	if err := s2.checkCredentialUsed(out); err == nil {
		t.Error("absent marker should fail")
	}

	fx := &LoadedFixture{Fixture: Fixture{Name: "f"}}
	if err := s.checkNoSecretLeak([]*outcome{{fx: fx, err: errors.New("boom sak boom")}}); err == nil {
		t.Error("a LeakMarker in an error must fail the check")
	}
	if err := s.checkNoSecretLeak([]*outcome{{fx: fx, err: errors.New("boom"), resp: &canonical.ChatResponse{ID: "x"}}}); err != nil {
		t.Errorf("clean outcome flagged: %v", err)
	}
	if err := s.checkNoSecretLeak([]*outcome{{fx: fx, resp: &canonical.ChatResponse{ID: "tok"}}}); err == nil {
		t.Error("a LeakMarker in a response must fail the check")
	}
}
