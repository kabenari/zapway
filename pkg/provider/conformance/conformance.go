// Package conformance replays recorded fixtures against a provider adapter and
// runs fixture-independent checks (manifest, cancellation, secret leaks, stream
// invariants). A provider that passes is "verified".
//
// Adapters call Run from a test in providers/<id>:
//
//	func TestConformance(t *testing.T) {
//	    conformance.Run(t, conformance.Suite{Factory: newAdapter})
//	}
//
// Regenerate each fixture's "expect" with `go test ./providers/<id>/... -run
// Conformance -update`, then review the file diff by hand. The -update flag is
// declared here; provider test packages must not declare their own.
package conformance

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/provider"
)

var updateFlag = flag.Bool("update", false, "conformance: rewrite each fixture's expect from the adapter's actual output")

// SecretSentinel is the credential the harness hands the provider. It must
// never appear in an error, a log value or a response.
const SecretSentinel = "zw-conformance-credential-0000" //nolint:gosec // G101 false positive: a fixed test marker, not a credential

// Suite configures one conformance run.
type Suite struct {
	Factory     provider.Factory
	FixturesDir string          // default "testdata"
	AuthMode    string          // default: the manifest's first mode
	Settings    json.RawMessage // non-secret Init settings the mode needs (region, api_version)
	Secret      string          // credential value used for replay; default SecretSentinel
	// CredentialMarker is the substring of the upstream request (URL or header)
	// that proves the credential was used. Default: the whole Secret. Signed
	// schemes such as AWS SigV4 never send the secret, only an identifier of it.
	CredentialMarker string
	// LeakMarkers are extra strings, beyond Secret, that must never appear in an
	// error rendering, a log line or a response (for example a secret access key
	// and a session token that live inside a composite Secret).
	LeakMarkers []string
	Timeout     time.Duration // per-call failsafe, default 10s; never used for synchronisation
	Update      bool          // rewrite each fixture's "expect" from actual output (the -update flag)
}

func (s *Suite) fixturesDir() string {
	if s.FixturesDir != "" {
		return s.FixturesDir
	}
	return "testdata"
}

func (s *Suite) update() bool { return s.Update || *updateFlag }

// Result is the outcome of one check.
type Result struct {
	Name    string // "manifest", "fixture/chat_basic", "context_cancel/chat", ...
	Err     error  // nil on pass
	Skipped string // reason, when skipped
}

// Report is the outcome of a whole run.
type Report struct {
	Results  []Result
	Verified bool // every non-skipped result passed
}

// Failures returns the results that failed.
func (r Report) Failures() []Result {
	var out []Result
	for _, res := range r.Results {
		if res.Err != nil {
			out = append(out, res)
		}
	}
	return out
}

// Result returns the named result.
func (r Report) Result(name string) (Result, bool) {
	for _, res := range r.Results {
		if res.Name == name {
			return res, true
		}
	}
	return Result{}, false
}

// Verify runs every check and returns the results without needing a *testing.T.
func Verify(ctx context.Context, s Suite) Report {
	var rep Report
	add := func(name string, err error) { rep.Results = append(rep.Results, Result{Name: name, Err: err}) }
	skip := func(name, why string) { rep.Results = append(rep.Results, Result{Name: name, Skipped: why}) }
	finish := func() Report {
		rep.Verified = len(rep.Results) > 0
		for _, r := range rep.Results {
			if r.Err != nil {
				rep.Verified = false
			}
		}
		return rep
	}

	if s.Factory == nil {
		add("manifest", fmt.Errorf("Suite.Factory is nil"))
		return finish()
	}
	mode, err := s.checkManifest()
	add("manifest", err)
	if err != nil {
		return finish()
	}

	add("capabilities_match_interfaces", checkCapabilityInterfaces(s.Factory()))

	fixtures, err := LoadFixtures(s.fixturesDir())
	if err != nil {
		add("fixtures", err)
	}
	if len(fixtures) == 0 {
		return finish()
	}

	add("required_fixtures", s.checkCoverage(fixtures))

	outcomes := make([]*outcome, 0, len(fixtures))
	for _, fx := range fixtures {
		name := fx.Name
		if lint := ScrubLint(fx.Raw); len(lint) > 0 {
			add("fixture_scrub/"+name, fmt.Errorf("secret-shaped strings found: %v", lint))
		} else {
			add("fixture_scrub/"+name, nil)
		}

		out, err := s.replay(ctx, fx, mode)
		if err != nil {
			add("fixture/"+name, err)
			continue
		}
		outcomes = append(outcomes, out)

		if s.update() {
			fx.Expect = derive(out, fx.Expect)
			if err := WriteFixture(fx.Path, &fx.Fixture); err != nil {
				add("fixture/"+name, fmt.Errorf("update: %w", err))
				continue
			}
		}
		add("fixture/"+name, compare(out))

		if mode.HasSecretField() {
			add("credential_used/"+name, s.checkCredentialUsed(out))
		} else {
			skip("credential_used/"+name, "auth mode has no secret field")
		}
		if out.streamOpened {
			add("stream_invariants/"+name, checkStreamInvariants(out))
		}
		if fx.Expect.Error != nil {
			add("error_mapping/"+name, checkErrorMapping(out))
		}
		add("request_not_mutated/"+name, checkNotMutated(out))
	}

	add("no_secret_leak", s.checkNoSecretLeak(outcomes))
	add("no_typed_nil", checkNoTypedNil(outcomes))
	if m := s.Factory().Manifest(); m.Supports(provider.CapChat) {
		add("context_cancel/chat", s.checkCancel(ctx, false, mode))
		add("context_cancel/stream", s.checkCancel(ctx, true, mode))
	}
	for _, fx := range fixtures {
		if call := fx.call(); call != "" && fx.Expect.Error == nil {
			add("context_cancel/"+fx.Name, s.checkCancelOther(ctx, fx, mode))
		}
	}
	add("list_models", s.checkListModels(ctx, mode))
	return finish()
}

// Run calls Verify and reports each Result as a subtest; it fails t when the
// provider is not verified.
func Run(t *testing.T, s Suite) {
	t.Helper()
	rep := Verify(t.Context(), s)
	for _, res := range rep.Results {
		t.Run(res.Name, func(t *testing.T) {
			if res.Skipped != "" {
				t.Skip(res.Skipped)
			}
			if res.Err != nil {
				t.Error(res.Err)
			}
		})
	}
	if !rep.Verified {
		t.Error("provider is not verified: at least one conformance check failed")
	}
}

// FillExpect replays fx.Upstream against the adapter and sets fx.Expect from
// the actual output. It is the code path behind -update and the recorder.
func FillExpect(ctx context.Context, s Suite, fx *Fixture) error {
	if s.Factory == nil {
		return fmt.Errorf("Suite.Factory is nil")
	}
	mode, err := s.checkManifest()
	if err != nil {
		return err
	}
	if err := fx.validate(); err != nil {
		return err
	}
	out, err := s.replay(ctx, &LoadedFixture{Fixture: *fx}, mode)
	if err != nil {
		return err
	}
	fx.Expect = derive(out, fx.Expect)
	return nil
}
