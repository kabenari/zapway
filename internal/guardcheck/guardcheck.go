// Package guardcheck runs the guardrail checks that ask somebody outside the
// gateway (WI-79): an admin's own web service, or a model that follows a rule.
// The fixed rules of internal/guardrails run first, so what they hide never
// leaves. No error made here holds an address, a credential, text or a
// service's own words.
package guardcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
)

// Direction says which way the text is going.
type Direction string

// Directions.
const (
	DirRequest Direction = "request"
	DirReply   Direction = "reply"
)

// Request is one text check.
type Request struct {
	Guardrail string
	Direction Direction
	Texts     []string
}

// Action is a check's answer.
type Action string

// Actions. Replace changes the texts.
const (
	Allow   Action = "allow"
	Block   Action = "block"
	Replace Action = "replace"
)

// Verdict is what a Checker found. Texts is set only for Replace and has one
// entry for each text sent.
type Verdict struct {
	Action Action
	Texts  []string
}

// Checker checks text. It is safe for concurrent use.
type Checker interface {
	Check(ctx context.Context, r Request) (Verdict, error)
}

// Failure is why a check could not be completed, as a fixed phrase that holds
// nothing of the request, the settings or the answer.
type Failure string

// Error implements error.
func (f Failure) Error() string { return string(f) }

// The failures.
const (
	FailTimeout             = Failure("the service did not answer in time")
	FailUnreachable         = Failure("the service could not be reached")
	FailAddress             = Failure("its address is not allowed")
	FailAnswer              = Failure("the answer could not be read")
	FailTooLong             = Failure("the text is over 256 KiB")
	FailUnreadable          = Failure("the content cannot be read")
	FailSecret              = Failure("the stored credential cannot be read")
	FailKind                = Failure("this kind of check is not available")
	FailSettings            = Failure("its settings are not valid")
	FailCredentials Failure = "the service refused the credentials"
	FailBusy        Failure = "the service is busy"
	FailOther               = Failure("the check could not be completed")
)

// Field types.
const (
	FieldText     = "text"
	FieldURL      = "url"
	FieldSecret   = "secret"
	FieldTextarea = "textarea"
	FieldSelect   = "select"
	FieldNumber   = "number"
	FieldModel    = "model"
	FieldKey      = "key"
)

// Option is one choice of a select field.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Field is one setting of a kind. It drives the form and the validation.
type Field struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Help  string `json:"help"`
	Type  string `json:"type"`
	// Destination marks a setting that decides where the text and the secrets
	// go: changing it needs the secrets again.
	Required    bool     `json:"required"`
	Destination bool     `json:"destination"`
	Options     []Option `json:"options,omitempty"`
	Default     string   `json:"default,omitempty"`
}

// Kind is one sort of outside check.
type Kind struct {
	ID, Name, Does, Misses, Docs string
	Fields                       []Field
	// CanHide says the kind may answer Replace.
	CanHide bool
	// Outside marks somebody else's service, which the page lists on its own.
	Outside bool
	// Receiver says who gets the text.
	Receiver func(settings map[string]string) string
	// New validates the configuration and does no I/O.
	New func(Config) (Checker, error)
}

// Config is what a Checker is made from.
type Config struct {
	Settings, Secrets map[string]string
	Env               Env
}

// JudgeFunc asks a model one question as a virtual key and returns its answer.
type JudgeFunc func(ctx context.Context, keyID, model string, body []byte) (answer string, err error)

// Env is what the gateway gives a Checker.
type Env struct {
	// HTTP follows no redirect, refuses private addresses and limits replies.
	HTTP      *http.Client
	CheckHost func(string) error
	// Listed reports whether the operator named the host in the allow list.
	Listed func(string) bool
	Judge  JudgeFunc
}

var kinds = map[string]Kind{}

// Register adds a kind. Call it only from an init function.
func Register(k Kind) {
	if _, dup := kinds[k.ID]; dup || k.ID == "" || k.New == nil || k.Receiver == nil {
		panic("guardcheck: bad or duplicate kind " + k.ID)
	}
	kinds[k.ID] = k
}

// Kinds lists the registered kinds by id.
func Kinds() []Kind {
	out := make([]Kind, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b Kind) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Lookup returns one kind.
func Lookup(id string) (Kind, bool) {
	k, ok := kinds[id]
	return k, ok
}

// Check is the stored configuration of one check. It holds no secrets.
type Check struct {
	Kind string `json:"kind"`
	// On is both, input or output.
	On string `json:"on"`
	// Mode is record or act.
	Mode string `json:"mode"`
	// OnError is block or allow. There is no default.
	OnError   string `json:"on_error"`
	TimeoutMS int    `json:"timeout_ms"`
	// Hold keeps a streamed reply back until it is checked.
	Hold               bool              `json:"hold"`
	AllowZeroRetention bool              `json:"allow_zero_retention"`
	Settings           map[string]string `json:"settings"`
}

// Values of Mode and OnError.
const (
	ModeRecord = "record"
	ModeAct    = "act"

	OnErrorBlock = "block"
	OnErrorAllow = "allow"
)

// Limits of a check.
const (
	MinTimeoutMS = 100
	MaxTimeoutMS = 30_000
	maxSetting   = 2048
	maxLongText  = 4 << 10
	maxSecret    = 8 << 10
)

// ParseCheck reads a stored or submitted check. Unknown fields are errors.
func ParseCheck(raw []byte) (Check, error) {
	var c Check
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Check{}, errors.New("check is not an object with known fields")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Check{}, errors.New("check is not one object")
	}
	return c, nil
}

// Validate checks c and its secrets against its kind. The message never repeats
// a value.
func (c Check) Validate(secrets map[string]string) error {
	k, ok := Lookup(c.Kind)
	switch {
	case !ok:
		return errors.New("kind is not a known check")
	case c.On != "both" && c.On != "input" && c.On != "output":
		return errors.New("on must be both, input or output")
	case c.Mode != ModeRecord && c.Mode != ModeAct:
		return errors.New("mode must be record or act")
	case c.OnError != OnErrorBlock && c.OnError != OnErrorAllow:
		return errors.New("on_error must be block or allow")
	case c.TimeoutMS < MinTimeoutMS || c.TimeoutMS > MaxTimeoutMS:
		return errors.New("timeout_ms must be 100 to 30000")
	case c.Hold && c.Mode != ModeAct:
		return errors.New("hold needs mode act")
	}
	known := map[string]Field{}
	for _, f := range k.Fields {
		known[f.Name] = f
		v := c.Settings[f.Name]
		if f.Type == FieldSecret {
			v = secrets[f.Name]
		}
		if f.Required && strings.TrimSpace(v) == "" {
			return errors.New(f.Name + " is required")
		}
	}
	for name, v := range c.Settings {
		f, ok := known[name]
		limit := maxSetting
		if f.Type == FieldTextarea {
			limit = maxLongText
		}
		switch {
		case !ok || f.Type == FieldSecret:
			return errors.New("settings has a field this check does not have")
		case len(v) > limit:
			return errors.New(name + " is too long")
		case f.Type == FieldSelect && v != "" && !slices.ContainsFunc(f.Options, func(o Option) bool { return o.Value == v }):
			return errors.New(name + " is not one of the choices")
		}
	}
	for name, v := range secrets {
		switch {
		case known[name].Type != FieldSecret:
			return errors.New("secrets has a field this check does not have")
		case len(v) > maxSecret || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r >= 0x7f }):
			return errors.New(name + " must be printable ASCII of at most 8 KiB")
		}
	}
	return nil
}

// Destinations is the destination settings of c, in the order of its kind: what
// its secrets are bound to.
func (c Check) Destinations() []string {
	k, _ := Lookup(c.Kind)
	var out []string
	for _, f := range k.Fields {
		if f.Destination {
			out = append(out, f.Name, c.Settings[f.Name])
		}
	}
	return out
}

// Receiver says who gets the text of c.
func (c Check) Receiver() string {
	k, ok := Lookup(c.Kind)
	if !ok {
		return ""
	}
	return k.Receiver(c.Settings)
}

// Input reports whether requests are checked.
func (c Check) Input() bool { return c.On != "output" }

// Output reports whether replies are checked.
func (c Check) Output() bool { return c.On != "input" }
