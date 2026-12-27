package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// capturedRequest is one request the adapter sent to the replay server.
type capturedRequest struct {
	Method string
	Path   string
	URL    string
	Header http.Header
	Body   []byte
}

// replayServer serves one fixture's Upstream and records what it receives.
type replayServer struct {
	*httptest.Server
	mu       sync.Mutex
	captured []capturedRequest
}

func newReplayServer(up Upstream) *replayServer {
	rs := &replayServer{}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		rs.mu.Lock()
		rs.captured = append(rs.captured, capturedRequest{
			Method: r.Method, Path: r.URL.Path, URL: r.URL.String(), Header: r.Header.Clone(), Body: body,
		})
		rs.mu.Unlock()
		for k, v := range up.Headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(up.Status)
		if b := up.bytes(); len(b) > 0 {
			_, _ = w.Write(b)
		}
		if up.AbortAfterBody {
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			panic(http.ErrAbortHandler) // drops the connection: the client sees an unexpected EOF
		}
	}))
	return rs
}

func (rs *replayServer) requests() []capturedRequest {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return append([]capturedRequest(nil), rs.captured...)
}

// blockingServer answers nothing: it signals receipt of a request and then
// waits until the request context ends or release is closed. It serves the
// cancellation checks without sleeps.
type blockingServer struct {
	*httptest.Server
	received chan struct{}
	release  chan struct{}
}

func newBlockingServer() *blockingServer {
	bs := &blockingServer{received: make(chan struct{}, 8), release: make(chan struct{})}
	bs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case bs.received <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-bs.release:
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	return bs
}

func (bs *blockingServer) close() {
	close(bs.release)
	bs.Close()
}

// newProvider builds and Inits a provider against baseURL.
func (s *Suite) newProvider(baseURL string, mode provider.AuthMode) (provider.Provider, error) {
	p := s.Factory()
	if p == nil {
		return nil, errors.New("factory returned nil")
	}
	creds := provider.StaticPool()
	if mode.HasSecretField() {
		creds = provider.StaticPool(provider.Credential{
			ID: "cred-1", Label: "conformance", Secret: secrets.NewSecret(s.secret()), Weight: 1,
		})
	}
	cfg := provider.Config{
		ProviderID: "conformance", Slug: "conformance", BaseURL: baseURL,
		AuthMode: s.AuthMode, Settings: s.Settings,
	}
	if err := p.Init(cfg, creds); err != nil {
		return nil, fmt.Errorf("init: %w", err)
	}
	return p, nil
}

// outcome is everything one fixture replay produced.
type outcome struct {
	fx        *LoadedFixture
	server    *replayServer
	reqBefore []byte
	reqAfter  []byte
	typedNil  bool

	resp    *canonical.ChatResponse
	events  []canonical.Event
	err     error
	phase   string // "open" or "mid_stream" when err != nil
	badNext error  // stream protocol violation found while draining
	// streamOpened is true when ChatStream returned a stream.
	streamOpened bool
	streamErr    error
	mapDirect    *gwerr.Error
	// Results of the non-chat calls.
	speech        string
	transcription *canonical.TranscriptionResponse
	decision      *canonical.DecisionResponse
}

func isTypedNil(err error) bool {
	if err == nil {
		return false
	}
	v := reflect.ValueOf(err)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

// replay runs one fixture against a fresh server and provider.
func (s *Suite) replay(ctx context.Context, fx *LoadedFixture, mode provider.AuthMode) (*outcome, error) {
	rs := newReplayServer(fx.Upstream)
	defer rs.Close()
	p, err := s.newProvider(rs.URL, mode)
	if err != nil {
		return nil, err
	}
	out := &outcome{fx: fx, server: rs}

	req := fx.Request
	if fx.isStream() {
		req.Stream = true
	}
	// The request the adapter is given, so mutation of it is detected.
	var sent any = &req
	switch fx.call() {
	case callSpeech:
		sent = fx.Speech
	case callTranscription:
		sent = fx.Transcription
	case callDecision:
		sent = fx.Decision
	}
	out.reqBefore, err = json.Marshal(sent)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	cctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()

	switch {
	case fx.call() != "":
		if err := callOther(cctx, p, &fx.Fixture, out); err != nil {
			return nil, err
		}
	case fx.isStream():
		s.drainStream(cctx, p, &req, out)
	default:
		resp, cerr := p.Chat(cctx, &req)
		if isTypedNil(cerr) {
			out.typedNil, cerr = true, nil
		}
		out.resp, out.err, out.phase = resp, cerr, "open"
		if cerr == nil && resp == nil {
			out.err = errors.New("chat returned a nil response and a nil error")
		}
	}
	out.reqAfter, _ = json.Marshal(sent)

	if e := fx.Expect.Error; e != nil && e.Phase != "mid_stream" && out.err != nil {
		hr := &http.Response{
			StatusCode: fx.Upstream.Status, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader("")),
		}
		for k, v := range fx.Upstream.Headers {
			hr.Header.Set(k, v)
		}
		out.mapDirect = p.MapError(hr, upstreamBytes(fx.Upstream))
	}
	return out, nil
}

func upstreamBytes(u Upstream) []byte { return u.bytes() }

// callOther drives a speech, transcription or decision fixture.
func callOther(ctx context.Context, p provider.Provider, fx *Fixture, out *outcome) error {
	out.phase = "open"
	var err error
	switch fx.call() {
	case callSpeech:
		sp, ok := p.(provider.Speaker)
		if !ok {
			return errors.New("the provider is not a provider.Speaker")
		}
		var resp *canonical.SpeechResponse
		if resp, err = sp.Speech(ctx, fx.Speech); err == nil {
			defer func() { _ = resp.Audio.Close() }()
			b, rerr := io.ReadAll(resp.Audio)
			out.speech = string(b)
			if rerr != nil {
				err, out.phase = rerr, "mid_stream"
			}
		}
	case callTranscription:
		tr, ok := p.(provider.Transcriber)
		if !ok {
			return errors.New("the provider is not a provider.Transcriber")
		}
		out.transcription, err = tr.Transcribe(ctx, fx.Transcription)
	default:
		de, ok := p.(provider.Decider)
		if !ok {
			return errors.New("the provider is not a provider.Decider")
		}
		out.decision, err = de.Decide(ctx, fx.Decision)
	}
	if isTypedNil(err) {
		out.typedNil, err = true, nil
	}
	out.err = err
	return nil
}

// drainStream opens a stream and reads it to the end, recording protocol violations.
func (s *Suite) drainStream(ctx context.Context, p provider.Provider, req *canonical.ChatRequest, out *outcome) {
	st, err := p.ChatStream(ctx, req)
	if isTypedNil(err) {
		out.typedNil, err = true, nil
	}
	if err != nil {
		out.err, out.phase = err, "open"
		return
	}
	if st == nil {
		out.err, out.phase = errors.New("ChatStream returned a nil stream and a nil error"), "open"
		return
	}
	out.streamOpened = true
	defer func() {
		if cerr := st.Close(); cerr != nil && out.badNext == nil {
			out.badNext = fmt.Errorf("close: %w", cerr)
		}
		if cerr := st.Close(); cerr != nil && out.badNext == nil {
			out.badNext = fmt.Errorf("second Close is not idempotent: %w", cerr)
		}
	}()
	for {
		ev, nerr := st.Next(ctx)
		if nerr == nil {
			out.events = append(out.events, ev)
			continue
		}
		if errors.Is(nerr, io.EOF) {
			// EOF must be sticky.
			for range 2 {
				if _, again := st.Next(ctx); !errors.Is(again, io.EOF) {
					out.badNext = fmt.Errorf("next after EOF returned %w, want io.EOF", again)
					break
				}
			}
			return
		}
		out.err, out.phase, out.streamErr = nerr, "mid_stream", nerr
		return
	}
}

// timeout and secret apply the Suite defaults.
func (s *Suite) timeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	return 10 * time.Second
}

func (s *Suite) credentialMarker() string {
	if s.CredentialMarker != "" {
		return s.CredentialMarker
	}
	return s.secret()
}

// leakMarkers returns every string that must not leak.
func (s *Suite) leakMarkers() []string {
	return append([]string{s.secret()}, s.LeakMarkers...)
}

func (s *Suite) secret() string {
	if s.Secret != "" {
		return s.Secret
	}
	return SecretSentinel
}
