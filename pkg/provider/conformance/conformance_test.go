package conformance_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/pkg/provider/conformance"
	"github.com/zapway/zapway/pkg/provider/providertest"
)

const fakeFixtures = "../providertest/testdata"

// copyFixtures copies the fake's fixtures into a temp dir, skipping those keep rejects.
func copyFixtures(t *testing.T, keep func(name string) bool) string {
	t.Helper()
	dst := t.TempDir()
	paths, err := filepath.Glob(filepath.Join(fakeFixtures, "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fake fixtures: %v", err)
	}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".json")
		if keep != nil && !keep(name) {
			continue
		}
		b, err := os.ReadFile(p) //nolint:gosec // G304: the test reads the repo's own fixtures
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, filepath.Base(p)), b, 0o600); err != nil { //nolint:gosec // G703: test writes into t.TempDir()
			t.Fatal(err)
		}
	}
	return dst
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

const minimalFixture = `{"name":"NAME","kind":"KIND","request":{"model":"m","messages":[]},"upstream":{"status":200},"expect":{}}`

func fixtureJSON(name, kind string) string {
	return strings.NewReplacer("NAME", name, "KIND", kind).Replace(minimalFixture)
}

func TestConformanceHarnessLoadsFixtures(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		content string
		wantErr string
	}{
		{"valid fixture loads", "a.json", fixtureJSON("a", "chat"), ""},
		{"file name must equal fixture name", "a.json", fixtureJSON("b", "chat"), "must equal the file name"},
		{"unknown kind is rejected", "a.json", fixtureJSON("a", "weird"), "unknown kind"},
		{"stream kind cannot call chat", "a.json",
			`{"name":"a","kind":"stream","call":"chat","request":{"model":"m","messages":[]},"upstream":{"status":200},"expect":{}}`,
			"cannot use call"},
		{"unknown JSON field is rejected", "a.json",
			`{"name":"a","kind":"chat","bogus":1,"request":{"model":"m","messages":[]},"upstream":{"status":200},"expect":{}}`,
			"bogus"},
		{"bad upstream status is rejected", "a.json",
			`{"name":"a","kind":"chat","request":{"model":"m","messages":[]},"upstream":{"status":0},"expect":{}}`,
			"out of range"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, tc.file, tc.content)
			fx, err := conformance.LoadFixtureFile(filepath.Join(dir, tc.file))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("load: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("load = %v, want error containing %q", err, tc.wantErr)
			}
			_ = fx
		})
	}
	t.Run("an empty directory is an error", func(t *testing.T) {
		if _, err := conformance.LoadFixtures(t.TempDir()); err == nil {
			t.Fatal("want error")
		}
	})
}

func TestConformanceHarnessScrubLint(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool // a finding is expected
	}{
		{"clean text passes", `{"text":"Say hello to the task-based world"}`, false},
		{"sk key", `{"k":"sk-abcdefgh12345678"}`, true},
		{"bearer token", `{"h":"Bearer abcdefghijkl"}`, true},
		{"aws access key id", `{"k":"AKIAABCDEFGHIJKLMNOP"}`, true},
		{"google api key", `{"k":"AIzaSyA-abcdefghijklmnopqrstuv"}`, true},
		{"google oauth token", `{"k":"ya29.a0AbCdEfGh"}`, true},
		{"jwt", `{"k":"eyJhbGciOiJI.eyJzdWIiOiIx"}`, true},
		{"pem block", `{"k":"-----BEGIN PRIVATE KEY-----"}`, true},
		{"email address", `{"k":"someone@example.com"}`, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := len(conformance.ScrubLint([]byte(tc.in))) > 0; got != tc.want {
				t.Fatalf("ScrubLint(%q) found=%v, want %v", tc.in, got, tc.want)
			}
		})
	}
	t.Run("a dirty fixture fails fixture_scrub", func(t *testing.T) {
		dir := copyFixtures(t, nil)
		p := filepath.Join(dir, "chat_basic.json")
		b, err := os.ReadFile(p) //nolint:gosec // G304: path inside t.TempDir()
		if err != nil {
			t.Fatal(err)
		}
		dirty := strings.Replace(string(b), "Say hello.", "mail me at someone@example.com", 1)
		if err := os.WriteFile(p, []byte(dirty), 0o600); err != nil { //nolint:gosec // G703: test writes into t.TempDir()
			t.Fatal(err)
		}
		rep := conformance.Verify(context.Background(), conformance.Suite{Factory: providertest.New, FixturesDir: dir})
		if res, _ := rep.Result("fixture_scrub/chat_basic"); res.Err == nil {
			t.Fatal("fixture_scrub/chat_basic must fail")
		}
	})
}

func TestConformanceHarnessRequiredCoverage(t *testing.T) {
	tests := []struct {
		name string
		drop func(name string) bool
	}{
		{"missing stream fixtures", func(n string) bool { return strings.HasPrefix(n, "stream_") }},
		{"missing tools fixtures", func(n string) bool { return strings.HasPrefix(n, "tools_") }},
		{"missing usage fixtures", func(n string) bool { return strings.HasPrefix(n, "usage_") }},
		{"missing 401", func(n string) bool { return n == "error_401" }},
		{"missing 429", func(n string) bool { return n == "error_429_retry_after" }},
		{"missing 5xx", func(n string) bool { return n == "error_500" || n == "error_503_retry_after" }},
		{"missing chat", func(n string) bool { return strings.HasPrefix(n, "chat_") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := copyFixtures(t, func(n string) bool { return !tc.drop(n) })
			rep := conformance.Verify(context.Background(), conformance.Suite{Factory: providertest.New, FixturesDir: dir})
			res, ok := rep.Result("required_fixtures")
			if !ok || res.Err == nil {
				t.Fatalf("required_fixtures must fail, got %+v", res)
			}
			if rep.Verified {
				t.Fatal("a provider without the required fixtures must not be verified")
			}
		})
	}
}

func TestConformanceHarnessUpdateRewritesExpect(t *testing.T) {
	dir := copyFixtures(t, nil)
	path := filepath.Join(dir, "chat_basic.json")
	fx, err := conformance.LoadFixtureFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := fx.Expect
	fx.Expect = conformance.Expect{}
	if err := conformance.WriteFixture(path, &fx.Fixture); err != nil {
		t.Fatal(err)
	}
	suite := conformance.Suite{Factory: providertest.New, FixturesDir: dir}

	rep := conformance.Verify(context.Background(), suite)
	if res, _ := rep.Result("fixture/chat_basic"); res.Err == nil || !strings.Contains(res.Err.Error(), "expect is empty") {
		t.Fatalf("an empty expect must fail without Update, got %v", res.Err)
	}

	suite.Update = true
	if rep := conformance.Verify(context.Background(), suite); !rep.Verified {
		t.Fatalf("Update run failed: %v", rep.Failures())
	}
	suite.Update = false
	if rep := conformance.Verify(context.Background(), suite); !rep.Verified {
		t.Fatalf("the rewritten fixture must pass without Update: %v", rep.Failures())
	}
	got, err := conformance.LoadFixtureFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wb, _ := json.Marshal(want)
	gb, _ := json.Marshal(got.Expect)
	if string(wb) != string(gb) {
		t.Fatalf("Update wrote a different expect:\n%s\n%s", wb, gb)
	}
	raw, _ := os.ReadFile(path) //nolint:gosec // G304: path inside t.TempDir()
	if !strings.HasSuffix(string(raw), "}\n") || !strings.Contains(string(raw), "\n  \"name\"") {
		t.Fatal("fixture must be written with two-space indent and a trailing newline")
	}
}

func TestConformanceHarnessFillExpect(t *testing.T) {
	fx, err := conformance.LoadFixtureFile(filepath.Join(fakeFixtures, "error_429_retry_after.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := fx.Fixture
	f.Expect = conformance.Expect{}
	if err := conformance.FillExpect(context.Background(), conformance.Suite{Factory: providertest.New}, &f); err != nil {
		t.Fatal(err)
	}
	e := f.Expect.Error
	if e == nil || e.Kind != gwerr.KindQuota || e.Status != 429 || e.RetryAfterMS != 7000 {
		t.Fatalf("FillExpect derived %+v", e)
	}
}

func TestConformanceHarnessVerifyNeedsFactoryAndFixtures(t *testing.T) {
	if rep := conformance.Verify(context.Background(), conformance.Suite{}); rep.Verified {
		t.Fatal("a nil factory must not verify")
	}
	rep := conformance.Verify(context.Background(), conformance.Suite{Factory: providertest.New, FixturesDir: t.TempDir()})
	if rep.Verified {
		t.Fatal("an empty fixture dir must not verify")
	}
	rep = conformance.Verify(context.Background(), conformance.Suite{Factory: providertest.New, FixturesDir: fakeFixtures, AuthMode: "nope"})
	if rep.Verified {
		t.Fatal("an unknown auth mode must not verify")
	}
}

func TestConformanceHarnessDetectsFaults(t *testing.T) {
	tests := []struct {
		name     string
		fault    providertest.Fault
		mustFail []string // exact result names that must fail
		allowed  []string // prefixes of the only results allowed to fail
	}{
		{"wrong error kind fails error_mapping", providertest.FaultWrongKind,
			[]string{"error_mapping/error_429_retry_after"}, []string{"error_mapping/"}},
		{"leaked secret fails no_secret_leak", providertest.FaultLeakSecret,
			[]string{"no_secret_leak"}, []string{"no_secret_leak"}},
		{"ignored context fails context_cancel", providertest.FaultIgnoreContext,
			[]string{"context_cancel/chat", "context_cancel/stream"}, []string{"context_cancel/"}},
		{"dropped usage fails fixture/usage_*", providertest.FaultDropUsage,
			[]string{"fixture/usage_cache_reasoning", "fixture/usage_stream"}, []string{"fixture/"}},
		{"typed nil error fails no_typed_nil", providertest.FaultTypedNil,
			[]string{"no_typed_nil"}, []string{"no_typed_nil"}},
		{"mutated request fails request_not_mutated", providertest.FaultMutateRequest,
			[]string{"request_not_mutated/chat_basic"}, []string{"request_not_mutated/"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := conformance.Verify(context.Background(), conformance.Suite{
				Factory: providertest.WithFault(tc.fault), FixturesDir: fakeFixtures,
				Timeout: 300 * time.Millisecond,
			})
			if rep.Verified {
				t.Fatal("a faulty provider must not be verified")
			}
			failed := map[string]bool{}
			for _, f := range rep.Failures() {
				failed[f.Name] = true
				ok := false
				for _, p := range tc.allowed {
					ok = ok || strings.HasPrefix(f.Name, p)
				}
				if !ok {
					t.Errorf("unrelated check failed: %s: %v", f.Name, f.Err)
				}
			}
			for _, want := range tc.mustFail {
				if !failed[want] {
					t.Errorf("expected %s to fail; failures: %v", want, rep.Failures())
				}
			}
		})
	}
	t.Run("a healthy provider passes", func(t *testing.T) {
		rep := conformance.Verify(context.Background(), conformance.Suite{Factory: providertest.New, FixturesDir: fakeFixtures})
		if !rep.Verified {
			t.Fatalf("failures: %v", rep.Failures())
		}
	})
}

func TestConformanceHarnessReportsMidStreamPartial(t *testing.T) {
	fx, err := conformance.LoadFixtureFile(filepath.Join(fakeFixtures, "stream_midstream_abort.json"))
	if err != nil {
		t.Fatal(err)
	}
	e := fx.Expect
	if e.Error == nil || e.Error.Phase != "mid_stream" || e.Error.Kind != gwerr.KindRetryable {
		t.Fatalf("expect.error = %+v", e.Error)
	}
	var sawUsage bool
	for _, ev := range e.Events {
		sawUsage = sawUsage || (ev.Usage != nil && ev.Usage.TotalTokens == 9)
	}
	if len(e.Events) != 3 || !sawUsage {
		t.Fatalf("partial events (with usage, so D3 settlement works) must survive the error: %+v", e.Events)
	}
	rep := conformance.Verify(context.Background(), conformance.Suite{Factory: providertest.New, FixturesDir: fakeFixtures})
	if res, ok := rep.Result("fixture/stream_midstream_abort"); !ok || res.Err != nil {
		t.Fatalf("fixture/stream_midstream_abort = %+v", res)
	}
}

func TestConformanceHarnessRunSkipsNonSecretModes(t *testing.T) {
	rep := conformance.Verify(context.Background(), conformance.Suite{
		Factory: providertest.New, FixturesDir: fakeFixtures, AuthMode: "none",
	})
	if !rep.Verified {
		t.Fatalf("failures: %v", rep.Failures())
	}
	var _ provider.Factory = providertest.New
}
