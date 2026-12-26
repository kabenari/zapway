package provider

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"

	"gopkg.in/yaml.v3"
)

// Capability names something a provider can do. The manifest lists them; the
// optional Go interfaces in this package are detected by type assertion.
type Capability string

// Known capabilities.
const (
	CapChat            Capability = "chat"
	CapStream          Capability = "stream"
	CapTools           Capability = "tools"
	CapVision          Capability = "vision"
	CapJSONSchema      Capability = "json_schema"
	CapReasoning       Capability = "reasoning"
	CapEmbeddings      Capability = "embeddings"
	CapResponses       Capability = "responses"
	CapMessages        Capability = "messages"
	CapImageGeneration Capability = "image_generation"
	CapTranscription   Capability = "transcription"
	CapRerank          Capability = "rerank"
	CapBatch           Capability = "batch"
	CapSpeech          Capability = "speech"
	CapDecisions       Capability = "decisions"
)

var knownCapabilities = []Capability{
	CapChat, CapStream, CapTools, CapVision, CapJSONSchema, CapReasoning, CapEmbeddings,
	CapResponses, CapMessages, CapImageGeneration, CapTranscription, CapRerank, CapBatch, CapSpeech, CapDecisions,
}

// Manifest describes a provider type. It is loaded from manifest.yaml, and the
// admin UI renders the provider setup form from it.
type Manifest struct {
	ID              string       `yaml:"id" json:"id"` // provider type, for example "azure-openai"
	Name            string       `yaml:"name" json:"name"`
	DocsURL         string       `yaml:"docs_url" json:"docs_url,omitempty"`
	DefaultBaseURL  string       `yaml:"default_base_url" json:"default_base_url,omitempty"`
	BaseURLRequired bool         `yaml:"base_url_required" json:"base_url_required"`
	Capabilities    []Capability `yaml:"capabilities" json:"capabilities"`
	AuthModes       []AuthMode   `yaml:"auth_modes" json:"auth_modes"` // the first mode is the default
}

// AuthMode is a named auth variant with its own setup-form fields.
type AuthMode struct {
	ID     string  `yaml:"id" json:"id"` // for example "api_key" or "iam_role"
	Name   string  `yaml:"name" json:"name"`
	Fields []Field `yaml:"fields" json:"fields"`
}

// Field is one setup-form field.
type Field struct {
	Name     string   `yaml:"name" json:"name"` // snake_case key in Settings, or in the credential blob
	Label    string   `yaml:"label" json:"label"`
	Type     string   `yaml:"type" json:"type"` // string | text | select | bool | int
	Required bool     `yaml:"required" json:"required"`
	Secret   bool     `yaml:"secret" json:"secret"` // stored encrypted, never returned by the API
	Default  string   `yaml:"default" json:"default,omitempty"`
	Help     string   `yaml:"help" json:"help,omitempty"`
	Options  []string `yaml:"options" json:"options,omitempty"` // for select
}

var (
	idPattern     = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	namePattern   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	fieldTypes    = []string{"string", "text", "select", "bool", "int"}
	secretTypes   = []string{"string", "text"}
	maxManifestID = 40
)

// ParseManifest decodes a manifest.yaml strictly (unknown keys are rejected)
// and validates it.
func ParseManifest(data []byte) (Manifest, error) {
	var m Manifest
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		if errors.Is(err, io.EOF) {
			return Manifest{}, errors.New("manifest: empty document")
		}
		return Manifest{}, fmt.Errorf("manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Validate checks every manifest rule and returns all problems at once
// (errors.Join), or nil.
func (m Manifest) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf("manifest: "+format, args...)) }

	if !idPattern.MatchString(m.ID) || len(m.ID) > maxManifestID {
		bad("id %q must match %s and be at most %d characters", m.ID, idPattern, maxManifestID)
	}
	if m.Name == "" {
		bad("name is required")
	}
	if m.DocsURL != "" && !isHTTPURL(m.DocsURL) {
		bad("docs_url %q must be an absolute http(s) URL", m.DocsURL)
	}
	if m.DefaultBaseURL != "" && !isHTTPURL(m.DefaultBaseURL) {
		bad("default_base_url %q must be an absolute http(s) URL", m.DefaultBaseURL)
	}

	if len(m.Capabilities) == 0 {
		bad("capabilities must not be empty")
	}
	seenCap := map[Capability]bool{}
	for _, c := range m.Capabilities {
		switch {
		case !slices.Contains(knownCapabilities, c):
			bad("unknown capability %q", c)
		case seenCap[c]:
			bad("duplicate capability %q", c)
		}
		seenCap[c] = true
	}
	if len(m.Capabilities) > 0 && !seenCap[CapChat] && !seenCap[CapSpeech] &&
		!seenCap[CapTranscription] && !seenCap[CapDecisions] {
		bad("capabilities must include %q, %q, %q or %q", CapChat, CapSpeech, CapTranscription, CapDecisions)
	}

	if len(m.AuthModes) == 0 {
		bad("at least one auth mode is required")
	}
	seenMode := map[string]bool{}
	for _, mode := range m.AuthModes {
		if !namePattern.MatchString(mode.ID) {
			bad("auth mode id %q must match %s", mode.ID, namePattern)
		}
		if seenMode[mode.ID] {
			bad("duplicate auth mode id %q", mode.ID)
		}
		seenMode[mode.ID] = true
		errs = append(errs, validateFields(mode)...)
	}
	return errors.Join(errs...)
}

func validateFields(mode AuthMode) []error {
	var errs []error
	bad := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("manifest: auth mode %q: "+format, append([]any{mode.ID}, args...)...))
	}
	seen := map[string]bool{}
	for _, f := range mode.Fields {
		if !namePattern.MatchString(f.Name) {
			bad("field name %q must match %s", f.Name, namePattern)
		}
		if seen[f.Name] {
			bad("duplicate field name %q", f.Name)
		}
		seen[f.Name] = true
		if !slices.Contains(fieldTypes, f.Type) {
			bad("field %q has unknown type %q", f.Name, f.Type)
		}
		if f.Type == "select" && len(f.Options) == 0 {
			bad("select field %q needs options", f.Name)
		}
		if f.Secret && !slices.Contains(secretTypes, f.Type) {
			bad("secret field %q must be of type string or text, not %q", f.Name, f.Type)
		}
	}
	return errs
}

func isHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// Supports reports whether the manifest lists c.
func (m Manifest) Supports(c Capability) bool { return slices.Contains(m.Capabilities, c) }

// Mode returns the auth mode with the given id; "" returns the first mode.
func (m Manifest) Mode(id string) (AuthMode, bool) {
	if id == "" {
		if len(m.AuthModes) == 0 {
			return AuthMode{}, false
		}
		return m.AuthModes[0], true
	}
	for _, mode := range m.AuthModes {
		if mode.ID == id {
			return mode, true
		}
	}
	return AuthMode{}, false
}

// HasSecretField reports whether the mode asks for a secret value.
func (a AuthMode) HasSecretField() bool {
	return slices.ContainsFunc(a.Fields, func(f Field) bool { return f.Secret })
}

// clone returns a deep copy, so registry callers cannot mutate stored manifests.
func (m Manifest) clone() Manifest {
	out := m
	out.Capabilities = slices.Clone(m.Capabilities)
	out.AuthModes = make([]AuthMode, len(m.AuthModes))
	for i, mode := range m.AuthModes {
		mode.Fields = slices.Clone(mode.Fields)
		for j := range mode.Fields {
			mode.Fields[j].Options = slices.Clone(mode.Fields[j].Options)
		}
		out.AuthModes[i] = mode
	}
	return out
}
