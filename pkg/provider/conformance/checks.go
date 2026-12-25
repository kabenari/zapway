package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// checkManifest validates the manifest and resolves the auth mode under test.
func (s *Suite) checkManifest() (provider.AuthMode, error) {
	p := s.Factory()
	if p == nil {
		return provider.AuthMode{}, errors.New("factory returned nil")
	}
	m := p.Manifest()
	if err := m.Validate(); err != nil {
		return provider.AuthMode{}, err
	}
	mode, ok := m.Mode(s.AuthMode)
	if !ok {
		return provider.AuthMode{}, fmt.Errorf("manifest %q has no auth mode %q", m.ID, s.AuthMode)
	}
	return mode, nil
}

// checkCapabilityInterfaces enforces that the manifest and the optional
// capability interfaces agree: a manifest that lists "embeddings" must
// implement provider.Embedder, and a provider that implements it must list the
// capability.
func checkCapabilityInterfaces(p provider.Provider) error {
	_, isEmbedder := p.(provider.Embedder)
	declared := p.Manifest().Supports(provider.CapEmbeddings)
	switch {
	case declared && !isEmbedder:
		return fmt.Errorf("manifest lists %q but the provider does not implement provider.Embedder", provider.CapEmbeddings)
	case !declared && isEmbedder:
		return fmt.Errorf("provider implements provider.Embedder but the manifest does not list %q", provider.CapEmbeddings)
	}
	return nil
}

// checkCoverage enforces the fixture set the spec requires.
func (s *Suite) checkCoverage(fixtures []*LoadedFixture) error {
	m := s.Factory().Manifest()
	have := map[FixtureKind]bool{}
	var has401, has429, has5xx bool
	for _, f := range fixtures {
		have[f.Kind] = true
		if f.Kind == FixtureError {
			switch st := f.Upstream.Status; {
			case st == 401:
				has401 = true
			case st == 429:
				has429 = true
			case st >= 500:
				has5xx = true
			}
		}
	}
	var errs []error
	need := func(ok bool, what string) {
		if !ok {
			errs = append(errs, fmt.Errorf("missing fixture: %s", what))
		}
	}
	need(have[FixtureChat], "a chat fixture")
	if m.Supports(provider.CapStream) {
		need(have[FixtureStream], "a stream fixture")
	}
	if m.Supports(provider.CapTools) {
		need(have[FixtureTools], "a tools fixture")
	}
	need(have[FixtureUsage], "a usage fixture")
	need(has401, "an error fixture with status 401")
	need(has429, "an error fixture with status 429")
	need(has5xx, "an error fixture with a status >= 500")
	return errors.Join(errs...)
}

// derive builds Expect from an actual outcome. MessageContains is carried over
// because it cannot be derived.
func derive(out *outcome, old Expect) Expect {
	var e Expect
	if out.err != nil {
		ee := &ExpectError{Kind: gwerr.KindOf(out.err)}
		var ge *gwerr.Error
		if errors.As(out.err, &ge) {
			ee.Status, ee.Code, ee.RetryAfterMS = ge.Status, ge.Code, ge.RetryAfter.Milliseconds()
		}
		if out.phase == "mid_stream" {
			ee.Phase = "mid_stream"
		}
		if old.Error != nil {
			ee.MessageContains = old.Error.MessageContains
		}
		e.Error = ee
	}
	if out.fx.isStream() {
		e.Events = toFixtureEvents(out.events)
	} else if out.err == nil {
		e.Response = out.resp
	}
	if out.fx.Kind == FixtureUsage {
		e.Usage = actualUsage(out)
	}
	return e
}

func actualUsage(out *outcome) *canonical.Usage {
	if out.fx.isStream() {
		resp, _ := canonical.Collect(context.Background(), canonical.NewSliceStream(out.events...))
		if resp != nil {
			return resp.Usage
		}
		return nil
	}
	if out.resp != nil {
		return out.resp.Usage
	}
	return nil
}

func pretty(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("<unencodable: %v>", err)
	}
	return string(b)
}

func jsonEqual(want, got any) (bool, string) {
	w, werr := json.Marshal(want)
	g, gerr := json.Marshal(got)
	if werr != nil || gerr != nil {
		return false, fmt.Sprintf("encode: %v %v", werr, gerr)
	}
	if bytes.Equal(w, g) {
		return true, ""
	}
	return false, fmt.Sprintf("--- want\n%s\n--- got\n%s", pretty(want), pretty(got))
}

// compare is the fixture/<name> check: replay output against Expect, plus Check.
// Error content (kind, status, code) is judged by error_mapping.
func compare(out *outcome) error {
	fx := out.fx
	if fx.expectEmpty() {
		return errors.New("expect is empty: run with -update, then review the diff by hand")
	}
	var errs []error
	if want := fx.Expect.Error; want != nil {
		wantPhase := want.Phase
		if wantPhase == "" {
			wantPhase = "open"
		}
		switch {
		case out.err == nil:
			errs = append(errs, fmt.Errorf("want an error in phase %q, got success", wantPhase))
		case out.phase != wantPhase:
			errs = append(errs, fmt.Errorf("error arrived in phase %q, want %q: %w", out.phase, wantPhase, out.err))
		}
	} else if out.err != nil {
		errs = append(errs, fmt.Errorf("unexpected error: %w", out.err))
	}
	if fx.isStream() {
		if ok, diff := jsonEqual(emptyIfNil(fx.Expect.Events), emptyIfNil(toFixtureEvents(out.events))); !ok {
			errs = append(errs, fmt.Errorf("stream events differ:\n%s", diff))
		}
	} else if fx.Expect.Error == nil {
		if fx.Expect.Response == nil {
			errs = append(errs, errors.New("expect.response is missing"))
		} else if ok, diff := jsonEqual(fx.Expect.Response, out.resp); !ok {
			errs = append(errs, fmt.Errorf("response differs:\n%s", diff))
		}
	}
	if fx.Kind == FixtureUsage {
		if fx.Expect.Usage == nil {
			errs = append(errs, errors.New("expect.usage is missing for a usage fixture"))
		} else if ok, diff := jsonEqual(fx.Expect.Usage, actualUsage(out)); !ok {
			errs = append(errs, fmt.Errorf("usage differs:\n%s", diff))
		}
	}
	errs = append(errs, checkUpstream(out)...)
	return errors.Join(errs...)
}

func emptyIfNil(v []FixtureEvent) []FixtureEvent {
	if v == nil {
		return []FixtureEvent{}
	}
	return v
}

func checkUpstream(out *outcome) []error {
	c := out.fx.Check
	if c == nil {
		return nil
	}
	reqs := out.server.requests()
	if len(reqs) == 0 {
		return []error{errors.New("the adapter sent no request upstream")}
	}
	r := reqs[0]
	var errs []error
	if c.Method != "" && r.Method != c.Method {
		errs = append(errs, fmt.Errorf("upstream method %s, want %s", r.Method, c.Method))
	}
	if c.Path != "" && r.Path != c.Path {
		errs = append(errs, fmt.Errorf("upstream path %s, want %s", r.Path, c.Path))
	}
	for _, h := range c.HeadersPresent {
		if r.Header.Get(h) == "" {
			errs = append(errs, fmt.Errorf("upstream request lacks header %s", h))
		}
	}
	if c.BodyModel != "" {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(r.Body, &body); err != nil {
			errs = append(errs, fmt.Errorf("upstream body is not JSON: %w", err))
		} else if body.Model != c.BodyModel {
			errs = append(errs, fmt.Errorf("upstream body model %q, want %q", body.Model, c.BodyModel))
		}
	}
	return errs
}

func (s *Suite) checkCredentialUsed(out *outcome) error {
	secret := s.credentialMarker()
	for _, r := range out.server.requests() {
		if strings.Contains(r.URL, secret) {
			return nil
		}
		for _, vs := range r.Header {
			if slices.ContainsFunc(vs, func(v string) bool { return strings.Contains(v, secret) }) {
				return nil
			}
		}
	}
	return errors.New("the credential never reached the upstream request (header or URL)")
}

func checkStreamInvariants(out *outcome) error {
	var errs []error
	if out.badNext != nil {
		errs = append(errs, out.badNext)
	}
	if len(out.events) == 0 {
		if out.err == nil {
			errs = append(errs, errors.New("stream delivered no events"))
		}
	} else if out.events[0].Type != canonical.EventStart {
		errs = append(errs, fmt.Errorf("first event is %q, want %q", out.events[0].Type, canonical.EventStart))
	}
	return errors.Join(errs...)
}

func checkErrorMapping(out *outcome) error {
	want := out.fx.Expect.Error
	if out.err == nil {
		return errors.New("no error returned")
	}
	var ge *gwerr.Error
	if !errors.As(out.err, &ge) || ge == nil {
		return fmt.Errorf("error is not a *gwerr.Error: %T", out.err)
	}
	var errs []error
	if ge.Kind != want.Kind {
		errs = append(errs, fmt.Errorf("kind %q, want %q", ge.Kind, want.Kind))
	}
	if ge.Status != want.Status {
		errs = append(errs, fmt.Errorf("status %d, want %d", ge.Status, want.Status))
	}
	if ge.Code != want.Code {
		errs = append(errs, fmt.Errorf("code %q, want %q", ge.Code, want.Code))
	}
	if got := ge.RetryAfter.Milliseconds(); got != want.RetryAfterMS {
		errs = append(errs, fmt.Errorf("retry_after_ms %d, want %d", got, want.RetryAfterMS))
	}
	if want.MessageContains != "" && !strings.Contains(ge.Message, want.MessageContains) {
		errs = append(errs, fmt.Errorf("message does not contain %q", want.MessageContains))
	}
	if d := out.mapDirect; want.Phase != "mid_stream" {
		switch {
		case d == nil:
			errs = append(errs, errors.New("MapError returned nil for a non-2xx reply"))
		case d.Kind != want.Kind || d.Status != want.Status:
			errs = append(errs, fmt.Errorf("MapError gave kind %q status %d, want %q %d", d.Kind, d.Status, want.Kind, want.Status))
		case d.RetryAfter.Milliseconds() != want.RetryAfterMS:
			errs = append(errs, fmt.Errorf("MapError gave retry_after_ms %d, want %d", d.RetryAfter.Milliseconds(), want.RetryAfterMS))
		}
	}
	return errors.Join(errs...)
}

func checkNotMutated(out *outcome) error {
	if bytes.Equal(out.reqBefore, out.reqAfter) {
		return nil
	}
	return fmt.Errorf("the adapter mutated the request:\n--- before\n%s\n--- after\n%s", out.reqBefore, out.reqAfter)
}

func checkNoTypedNil(outcomes []*outcome) error {
	var bad []string
	for _, o := range outcomes {
		if o.typedNil {
			bad = append(bad, o.fx.Name)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("Chat/ChatStream returned a nil *gwerr.Error wrapped in a non-nil error for: %v", bad)
	}
	return nil
}

// checkNoSecretLeak looks for the credential in every error rendering the host
// might log or return, and in every response.
func (s *Suite) checkNoSecretLeak(outcomes []*outcome) error {
	markers := s.leakMarkers()
	var errs []error
	leak := func(fixture, where string) {
		errs = append(errs, fmt.Errorf("%s: the credential appears in %s", fixture, where))
	}
	has := func(text string) bool {
		return slices.ContainsFunc(markers, func(m string) bool { return m != "" && strings.Contains(text, m) })
	}
	for _, o := range outcomes {
		name := o.fx.Name
		if o.err != nil {
			var buf bytes.Buffer
			slog.New(slog.NewTextHandler(&buf, nil)).Info("provider error", "err", o.err)
			renders := map[string]string{
				"Error()": o.err.Error(),
				"%v":      fmt.Sprintf("%v", o.err),
				"%+v":     fmt.Sprintf("%+v", o.err),
				"%#v":     fmt.Sprintf("%#v", o.err),
				"slog":    buf.String(),
			}
			for e := o.err; e != nil; e = errors.Unwrap(e) {
				renders["error chain text"] += e.Error() + "\n"
			}
			var ge *gwerr.Error
			if errors.As(o.err, &ge) && ge != nil {
				renders["gwerr.Error.Message"] = ge.Message
				renders["gwerr.Error.Code"] = ge.Code
			}
			for where, text := range renders {
				if has(text) {
					leak(name, where)
				}
			}
		}
		if o.resp != nil {
			if b, _ := json.Marshal(o.resp); has(string(b)) {
				leak(name, "the response")
			}
		}
		if len(o.events) > 0 {
			if b, _ := json.Marshal(o.events); has(string(b)) {
				leak(name, "the stream events")
			}
		}
	}
	return errors.Join(errs...)
}

func minimalRequest() *canonical.ChatRequest {
	return &canonical.ChatRequest{
		Model:    "conformance",
		Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent("ping")}},
	}
}

// checkCancel verifies a cancelled context ends a call that is blocked upstream.
// The harness waits on channels; Timeout is only a failsafe.
func (s *Suite) checkCancel(parent context.Context, stream bool, mode provider.AuthMode) error {
	bs := newBlockingServer()
	defer bs.close()
	p, err := s.newProvider(bs.URL, mode)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		if stream {
			st, err := p.ChatStream(ctx, minimalRequest())
			if err == nil {
				_ = st.Close()
				err = errors.New("stream opened although the upstream never answered")
			}
			done <- err
			return
		}
		_, err := p.Chat(ctx, minimalRequest())
		if err == nil {
			err = errors.New("chat succeeded although the upstream never answered")
		}
		done <- err
	}()

	failsafe := time.NewTimer(s.timeout())
	defer failsafe.Stop()
	select {
	case <-bs.received:
	case err := <-done:
		return fmt.Errorf("the call returned before the upstream received it: %w", err)
	case <-failsafe.C:
		return errors.New("the upstream never received the request")
	}
	cancel()
	select {
	case callErr := <-done:
		_ = callErr // the goroutine turns "no error" into an error, so any value means the call ended
		return nil
	case <-failsafe.C:
		return errors.New("the call did not return after its context was cancelled (the adapter ignores ctx)")
	}
}

// checkListModels verifies ListModels neither panics nor hangs. Against a 404
// upstream it may return ErrNotSupported or an error; the model shape is not checked.
func (s *Suite) checkListModels(parent context.Context, mode provider.AuthMode) (err error) {
	rs := newReplayServer(Upstream{Status: http.StatusNotFound, Body: json.RawMessage(`{"error":{"message":"not found"}}`)})
	defer rs.Close()
	p, perr := s.newProvider(rs.URL, mode)
	if perr != nil {
		return perr
	}
	ctx, cancel := context.WithTimeout(parent, s.timeout())
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("ListModels panicked: %v", r)
		}
	}()
	_, _ = p.ListModels(ctx)
	return nil
}
