package conformance

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// FixtureKind says what a fixture exercises.
type FixtureKind string

// Fixture kinds.
const (
	FixtureChat   FixtureKind = "chat"
	FixtureStream FixtureKind = "stream"
	FixtureTools  FixtureKind = "tools"
	FixtureError  FixtureKind = "error"
	FixtureUsage  FixtureKind = "usage"
	// Kinds of the non-chat calls. An error fixture for one of them uses kind
	// "error" with the matching "call".
	FixtureSpeech        FixtureKind = "speech"
	FixtureTranscription FixtureKind = "transcription"
	FixtureDecision      FixtureKind = "decision"
)

func (k FixtureKind) valid() bool {
	switch k {
	case FixtureChat, FixtureStream, FixtureTools, FixtureError, FixtureUsage,
		FixtureSpeech, FixtureTranscription, FixtureDecision:
		return true
	}
	return false
}

// Fixture is one recorded, scrubbed upstream exchange plus what the adapter
// must make of it. One fixture per file in providers/<id>/testdata/*.json; the
// file name without ".json" must equal Name.
type Fixture struct {
	Name string      `json:"name"`
	Kind FixtureKind `json:"kind"`
	// Call is "chat" (default), "stream", "speech", "transcription" or
	// "decision"; kind stream and the non-chat kinds imply it.
	Call    string                `json:"call,omitempty"`
	Request canonical.ChatRequest `json:"request"`
	// The request of a non-chat call.
	Speech        *canonical.SpeechRequest        `json:"speech,omitempty"`
	Transcription *canonical.TranscriptionRequest `json:"transcription,omitempty"`
	Decision      *canonical.DecisionRequest      `json:"decision,omitempty"`
	Upstream      Upstream                        `json:"upstream"`
	Check         *UpstreamCheck                  `json:"check,omitempty"`
	Expect        Expect                          `json:"expect"`
}

// Upstream is what the replay server answers.
type Upstream struct {
	Status         int               `json:"status"`
	Headers        map[string]string `json:"headers,omitempty"`
	Body           json.RawMessage   `json:"body,omitempty"`             // JSON reply
	BodyText       string            `json:"body_text,omitempty"`        // raw bytes, for SSE
	BodyBase64     string            `json:"body_base64,omitempty"`      // raw bytes, base64 encoded, for binary framing such as AWS eventstream
	AbortAfterBody bool              `json:"abort_after_body,omitempty"` // drop the connection after the body: a mid-stream failure
}

// UpstreamCheck asserts on what the adapter sent.
type UpstreamCheck struct {
	Method         string   `json:"method,omitempty"`
	Path           string   `json:"path,omitempty"` // exact request path
	HeadersPresent []string `json:"headers_present,omitempty"`
	BodyModel      string   `json:"body_model,omitempty"` // top-level "model" in the sent JSON body
	// Query lists query parameters the request must carry.
	Query map[string]string `json:"query,omitempty"`
	// BodyContains lists substrings the sent body must hold.
	BodyContains []string `json:"body_contains,omitempty"`
}

// Expect is what the adapter must produce.
type Expect struct {
	Response *canonical.ChatResponse `json:"response,omitempty"` // call chat
	Events   []FixtureEvent          `json:"events,omitempty"`   // call stream; events delivered before any error
	Usage    *canonical.Usage        `json:"usage,omitempty"`    // usage kind
	Error    *ExpectError            `json:"error,omitempty"`
	// Results of the non-chat calls.
	Speech        string                           `json:"speech,omitempty"` // the audio bytes, as text
	Transcription *canonical.TranscriptionResponse `json:"transcription,omitempty"`
	Decision      *canonical.DecisionResponse      `json:"decision,omitempty"`
}

// ExpectError is the normalised error the adapter must produce.
type ExpectError struct {
	Kind            gwerr.Kind `json:"kind"`
	Status          int        `json:"status,omitempty"`
	Code            string     `json:"code,omitempty"`
	RetryAfterMS    int64      `json:"retry_after_ms,omitempty"`
	MessageContains string     `json:"message_contains,omitempty"`
	Phase           string     `json:"phase,omitempty"` // "open" (default; from Chat or ChatStream) or "mid_stream" (from Next)
}

// FixtureEvent mirrors canonical.Event with JSON tags.
type FixtureEvent struct {
	Type         canonical.EventType    `json:"type"`
	ID           string                 `json:"id,omitempty"`
	Model        string                 `json:"model,omitempty"`
	Choice       int                    `json:"choice,omitempty"`
	Delta        *FixtureDelta          `json:"delta,omitempty"`
	FinishReason canonical.FinishReason `json:"finish_reason,omitempty"`
	Usage        *canonical.Usage       `json:"usage,omitempty"`
}

// FixtureDelta mirrors canonical.Delta.
type FixtureDelta struct {
	Role               canonical.Role   `json:"role,omitempty"`
	Text               string           `json:"text,omitempty"`
	Reasoning          string           `json:"reasoning,omitempty"`
	ReasoningSignature string           `json:"reasoning_signature,omitempty"`
	ToolCall           *FixtureToolCall `json:"tool_call,omitempty"`
}

// FixtureToolCall mirrors canonical.ToolCallDelta.
type FixtureToolCall struct {
	Index     int    `json:"index"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// ToFixtureEvent converts a canonical event.
func ToFixtureEvent(e canonical.Event) FixtureEvent {
	fe := FixtureEvent{
		Type: e.Type, ID: e.ID, Model: e.Model, Choice: e.Choice,
		FinishReason: e.FinishReason, Usage: e.Usage,
	}
	if e.Type == canonical.EventDelta {
		d := &FixtureDelta{
			Role: e.Delta.Role, Text: e.Delta.Text,
			Reasoning: e.Delta.Reasoning, ReasoningSignature: e.Delta.ReasoningSignature,
		}
		if tc := e.Delta.ToolCall; tc != nil {
			d.ToolCall = &FixtureToolCall{Index: tc.Index, ID: tc.ID, Name: tc.Name, Arguments: tc.Arguments}
		}
		fe.Delta = d
	}
	return fe
}

func toFixtureEvents(evs []canonical.Event) []FixtureEvent {
	out := make([]FixtureEvent, len(evs))
	for i, e := range evs {
		out[i] = ToFixtureEvent(e)
	}
	return out
}

// Non-chat calls; each equals its fixture kind.
const (
	callSpeech        = string(FixtureSpeech)
	callTranscription = string(FixtureTranscription)
	callDecision      = string(FixtureDecision)
)

// call is the provider method the fixture drives, "" for Chat or ChatStream.
func (f *Fixture) call() string {
	switch f.Kind {
	case FixtureSpeech, FixtureTranscription, FixtureDecision:
		return string(f.Kind)
	}
	switch f.Call {
	case callSpeech, callTranscription, callDecision:
		return f.Call
	}
	return ""
}

// isStream reports whether the fixture drives ChatStream.
func (f *Fixture) isStream() bool { return f.Kind == FixtureStream || f.Call == "stream" }

func (f *Fixture) validate() error {
	var errs []error
	if !f.Kind.valid() {
		errs = append(errs, fmt.Errorf("unknown kind %q", f.Kind))
	}
	switch f.Call {
	case "", "chat", "stream", callSpeech, callTranscription, callDecision:
	default:
		errs = append(errs, fmt.Errorf("unknown call %q", f.Call))
	}
	switch c := f.call(); {
	case c == callSpeech && f.Speech == nil:
		errs = append(errs, errors.New(`a speech fixture needs "speech"`))
	case c == callTranscription && f.Transcription == nil:
		errs = append(errs, errors.New(`a transcription fixture needs "transcription"`))
	case c == callDecision && f.Decision == nil:
		errs = append(errs, errors.New(`a decision fixture needs "decision"`))
	}
	if f.Kind == FixtureStream && f.Call == "chat" {
		errs = append(errs, errors.New(`kind stream cannot use call "chat"`))
	}
	if f.Upstream.Status < 100 || f.Upstream.Status > 599 {
		errs = append(errs, fmt.Errorf("upstream.status %d out of range", f.Upstream.Status))
	}
	if n := countSet(len(f.Upstream.Body) > 0, f.Upstream.BodyText != "", f.Upstream.BodyBase64 != ""); n > 1 {
		errs = append(errs, errors.New("upstream sets more than one of body, body_text and body_base64"))
	}
	if f.Upstream.BodyBase64 != "" {
		if _, err := base64.StdEncoding.DecodeString(f.Upstream.BodyBase64); err != nil {
			errs = append(errs, fmt.Errorf("upstream.body_base64 is not valid base64: %w", err))
		}
	}
	if e := f.Expect.Error; e != nil && e.Phase != "" && e.Phase != "open" && e.Phase != "mid_stream" {
		errs = append(errs, fmt.Errorf("unknown expect.error.phase %q", e.Phase))
	}
	return errors.Join(errs...)
}

func countSet(flags ...bool) int {
	n := 0
	for _, f := range flags {
		if f {
			n++
		}
	}
	return n
}

// bytes returns the reply body the replay server writes: the JSON body, the
// raw text, or the decoded base64 payload.
func (u Upstream) bytes() []byte {
	switch {
	case len(u.Body) > 0:
		return u.Body
	case u.BodyBase64 != "":
		b, _ := base64.StdEncoding.DecodeString(u.BodyBase64)
		return b
	}
	return []byte(u.BodyText)
}

// expectEmpty reports whether no expectation has been recorded yet.
func (f *Fixture) expectEmpty() bool {
	e := f.Expect
	return e.Response == nil && len(e.Events) == 0 && e.Usage == nil && e.Error == nil &&
		e.Speech == "" && e.Transcription == nil && e.Decision == nil
}

// LoadedFixture is a parsed fixture and its raw file bytes (for the scrub lint).
type LoadedFixture struct {
	Fixture
	Path string
	Raw  []byte
}

// LoadFixtureFile reads and strictly decodes one fixture file.
func LoadFixtureFile(path string) (*LoadedFixture, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the path is in the provider author's own testdata directory
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f Fixture
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	want := strings.TrimSuffix(filepath.Base(path), ".json")
	if f.Name != want {
		return nil, fmt.Errorf("%s: name %q must equal the file name %q", filepath.Base(path), f.Name, want)
	}
	if err := f.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if f.Upstream.BodyBase64 != "" {
		// The scrub lint also sees the printable runs of the decoded payload.
		raw = append(append([]byte(nil), raw...), printableRuns(f.Upstream.bytes())...)
	}
	return &LoadedFixture{Fixture: f, Path: path, Raw: raw}, nil
}

// LoadFixtures reads every *.json file in dir, sorted by name.
func LoadFixtures(dir string) ([]*LoadedFixture, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, fmt.Errorf("no fixtures (*.json) in %s", dir)
	}
	var out []*LoadedFixture
	var errs []error
	for _, p := range paths {
		f, err := LoadFixtureFile(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, f)
	}
	return out, errors.Join(errs...)
}

// WriteFixture writes f to path with two-space indent and a trailing newline.
func WriteFixture(path string, f *Fixture) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644) //nolint:gosec // G306: fixtures are public repo files
}

// printableRuns returns the runs of at least 8 printable ASCII bytes in b,
// newline separated, so the scrub patterns can see inside binary payloads.
func printableRuns(b []byte) []byte {
	var out, run []byte
	flush := func() {
		if len(run) >= 8 {
			out = append(append(out, '\n'), run...)
		}
		run = run[:0]
	}
	for _, c := range b {
		if c >= 0x20 && c < 0x7f {
			run = append(run, c)
			continue
		}
		flush()
	}
	flush()
	return out
}

var scrubPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"sk- API key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)},
	{"Bearer token", regexp.MustCompile(`Bearer\s+[A-Za-z0-9._~+/=-]{8,}`)},
	{"AWS access key id", regexp.MustCompile(`AKIA[0-9A-Z]{16}`)},
	{"Google API key", regexp.MustCompile(`AIza[0-9A-Za-z_-]{20,}`)},
	{"Google OAuth token", regexp.MustCompile(`ya29\.[0-9A-Za-z_-]{8,}`)},
	{"JWT", regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)},
	{"PEM block", regexp.MustCompile(`-----BEGIN [A-Z ]+-----`)},
	{"email address", regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+\.[A-Za-z]{2,}`)},
}

// ScrubLint reports secret-shaped strings found in data. It is a coarse
// backstop for the recorder's scrub, not a replacement for human review.
func ScrubLint(data []byte) []string {
	var found []string
	for _, p := range scrubPatterns {
		if p.re.Match(data) {
			found = append(found, p.name)
		}
	}
	return found
}
