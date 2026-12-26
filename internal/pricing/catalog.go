package pricing

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
)

// ErrInvalid wraps every parse and validation error from this package.
var ErrInvalid = errors.New("pricing: invalid")

const (
	schemaVersion = 1
	currencyUSD   = "USD"
	dateLayout    = "2006-01-02"
)

// Meta is informational model data from the catalogue.
type Meta struct {
	ContextWindow, MaxOutputTokens int
	Modalities                     []string
}

// Entry is one parsed catalogue or override row.
type Entry struct {
	Provider, ID string
	Aliases      []string
	Rates        Rates
	Meta         Meta
}

// priceKey is the catalogue key: provider type plus upstream model id.
type priceKey struct{ provider, id string }

// Info summarises a catalogue for the startup log.
type Info struct {
	Version        int
	Updated        string
	Models         int // models in the catalogue after overrides
	OverrideModels int // override entries applied
}

// Catalog is an immutable price table. A nil *Catalog is valid and empty.
type Catalog struct {
	version  int
	updated  string
	entries  map[priceKey]Entry    // by primary id
	aliases  map[priceKey]priceKey // alias -> primary id
	override int
	warnings []string
}

// file is the YAML schema shared by the catalogue and the override file.
type file struct {
	Version  int         `yaml:"version"`
	Currency string      `yaml:"currency"`
	Updated  string      `yaml:"updated"`
	Models   []fileModel `yaml:"models"`
}

type fileModel struct {
	Provider  string   `yaml:"provider"`
	ID        string   `yaml:"id"`
	Aliases   []string `yaml:"aliases"`
	Input     *float64 `yaml:"input_per_mtok"`
	Output    *float64 `yaml:"output_per_mtok"`
	Cached    *float64 `yaml:"cached_input_per_mtok"`
	Minute    *float64 `yaml:"per_minute"`
	MChar     *float64 `yaml:"per_million_characters"`
	Context   int      `yaml:"context_window"`
	MaxOutput int      `yaml:"max_output_tokens"`
	Modality  []string `yaml:"modalities"`
}

var yamlLine = regexp.MustCompile(`line (\d+)`)

// decode parses one strict YAML document. Errors carry a line number only,
// never file content.
func decode(data []byte) (*file, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var f file
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: file is empty", ErrInvalid)
		}
		return nil, fmt.Errorf("%w: malformed YAML%s", ErrInvalid, lineOf(err))
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: more than one YAML document", ErrInvalid)
	}
	if f.Version != schemaVersion {
		return nil, fmt.Errorf("%w: unsupported version (this binary understands %d)", ErrInvalid, schemaVersion)
	}
	if f.Currency != currencyUSD {
		return nil, fmt.Errorf("%w: currency must be %s", ErrInvalid, currencyUSD)
	}
	if f.Updated != "" {
		if _, err := time.Parse(dateLayout, f.Updated); err != nil {
			return nil, fmt.Errorf("%w: updated must be a YYYY-MM-DD date", ErrInvalid)
		}
	}
	return &f, nil
}

func lineOf(err error) string {
	if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
		return " near line " + m[1]
	}
	return ""
}

// toEntry validates one row. When full is true both prices are required.
func toEntry(m fileModel, full bool) (Entry, error) {
	if m.Provider == "" || m.ID == "" {
		return Entry{}, fmt.Errorf("%w: every model needs provider and id", ErrInvalid)
	}
	name := m.Provider + "/" + m.ID
	var r Rates
	for _, p := range []struct {
		key  string
		v    *float64
		dst  *int64
		flag uint8
	}{
		{keyInput, m.Input, &r.Input, setInput},
		{keyOutput, m.Output, &r.Output, setOutput},
		{keyCached, m.Cached, &r.CachedInput, setCached},
		{keyMinute, m.Minute, &r.PerMinute, setMinute},
		{keyMChar, m.MChar, &r.PerMChar, setChar},
	} {
		if p.v == nil {
			continue
		}
		if why := checkUSD(*p.v); why != "" {
			return Entry{}, fmt.Errorf("%w: %s: %s %s", ErrInvalid, name, p.key, why)
		}
		*p.dst = usdToNano(*p.v)
		r.set |= p.flag
	}
	audio := r.set&(setMinute|setChar) != 0 && r.set&(setInput|setOutput|setCached) == 0
	if full && !r.Priced() && !audio {
		return Entry{}, fmt.Errorf("%w: %s: input_per_mtok and output_per_mtok, or an audio price, are required", ErrInvalid, name)
	}
	if r.set&setCached != 0 && r.set&setInput != 0 && r.CachedInput > r.Input {
		return Entry{}, fmt.Errorf("%w: %s: %s must not exceed %s", ErrInvalid, name, keyCached, keyInput)
	}
	if m.Context < 0 || m.MaxOutput < 0 {
		return Entry{}, fmt.Errorf("%w: %s: limits must not be negative", ErrInvalid, name)
	}
	return Entry{
		Provider: m.Provider, ID: m.ID, Aliases: m.Aliases, Rates: r,
		Meta: Meta{ContextWindow: m.Context, MaxOutputTokens: m.MaxOutput, Modalities: m.Modality},
	}, nil
}

func entries(f *file, full bool) ([]Entry, error) {
	seen := make(map[priceKey]bool)
	out := make([]Entry, 0, len(f.Models))
	for _, m := range f.Models {
		e, err := toEntry(m, full)
		if err != nil {
			return nil, err
		}
		for _, id := range append([]string{e.ID}, e.Aliases...) {
			k := priceKey{e.Provider, id}
			if id == "" || seen[k] {
				return nil, fmt.Errorf("%w: %s/%s: duplicate or empty id or alias", ErrInvalid, e.Provider, id)
			}
			seen[k] = true
		}
		out = append(out, e)
	}
	return out, nil
}

// ParseCatalog parses the shipped catalogue. It is strict: unknown fields,
// more than one document, a wrong version or currency, a missing price or a
// duplicate id are errors. Every error wraps ErrInvalid.
func ParseCatalog(data []byte) (*Catalog, error) {
	f, err := decode(data)
	if err != nil {
		return nil, err
	}
	if f.Updated == "" {
		return nil, fmt.Errorf("%w: updated is required", ErrInvalid)
	}
	es, err := entries(f, true)
	if err != nil {
		return nil, err
	}
	c := &Catalog{
		version: f.Version, updated: f.Updated,
		entries: make(map[priceKey]Entry, len(es)), aliases: make(map[priceKey]priceKey),
	}
	for _, e := range es {
		c.put(e)
	}
	return c, nil
}

// ParseOverrides parses an override file. It is as strict as ParseCatalog,
// except that an entry may set any subset of the prices.
func ParseOverrides(data []byte) ([]Entry, error) {
	f, err := decode(data)
	if err != nil {
		return nil, err
	}
	return entries(f, false)
}

func (c *Catalog) put(e Entry) {
	k := priceKey{e.Provider, e.ID}
	c.entries[k] = e
	for _, a := range e.Aliases {
		c.aliases[priceKey{e.Provider, a}] = k
	}
}

func (c *Catalog) primary(k priceKey) (priceKey, bool) {
	if _, ok := c.entries[k]; ok {
		return k, true
	}
	p, ok := c.aliases[k]
	return p, ok
}

// WithOverrides returns a new Catalog with es merged on top, per field. An
// entry for an unknown model defines it; if it sets only some prices the
// model stays unpriced and a warning is recorded. It never fails.
func (c *Catalog) WithOverrides(es []Entry) *Catalog {
	n := &Catalog{entries: map[priceKey]Entry{}, aliases: map[priceKey]priceKey{}}
	if c != nil {
		n.version, n.updated = c.version, c.updated
		maps.Copy(n.entries, c.entries)
		maps.Copy(n.aliases, c.aliases)
		n.override = c.override
		n.warnings = append(n.warnings, c.warnings...)
	}
	for _, o := range es {
		n.override++
		if p, ok := n.primary(priceKey{o.Provider, o.ID}); ok {
			base := n.entries[p]
			base.Rates = Merge(base.Rates, o.Rates)
			n.entries[p] = base
			continue
		}
		n.put(o)
		if !o.Rates.Priced() && o.Rates.set&(setMinute|setChar) == 0 {
			n.warnings = append(n.warnings, fmt.Sprintf(
				"pricing override for %s/%s sets only some prices and the model is not in the catalogue; it stays unpriced", o.Provider, o.ID))
		}
	}
	return n
}

// Lookup returns the catalogue and override-file rates for a model. The bool
// reports whether the model is known, not whether it is priced.
func (c *Catalog) Lookup(providerType, id string) (Rates, bool) {
	if c == nil {
		return Rates{}, false
	}
	p, ok := c.primary(priceKey{providerType, id})
	if !ok {
		return Rates{}, false
	}
	return c.entries[p].Rates, true
}

// Meta returns the informational catalogue data for a model (context window,
// max output, modalities). ok is false when the model is not in the catalogue.
// A nil *Catalog is valid and always reports false.
func (c *Catalog) Meta(providerType, id string) (Meta, bool) {
	if c == nil {
		return Meta{}, false
	}
	p, ok := c.primary(priceKey{providerType, id})
	if !ok {
		return Meta{}, false
	}
	return c.entries[p].Meta, true
}

// Resolve returns the effective rates: the catalogue, then the override file,
// then modelOverride, merged per field. The bool reports whether the result
// is Priced. It is allocation-free and safe for the request path.
func (c *Catalog) Resolve(providerType, id string, modelOverride Rates) (Rates, bool) {
	base, _ := c.Lookup(providerType, id)
	r := Merge(base, modelOverride)
	return r, r.Priced()
}

// Warnings lists load-time problems that did not stop the load.
func (c *Catalog) Warnings() []string {
	if c == nil {
		return nil
	}
	w := append([]string(nil), c.warnings...)
	sort.Strings(w)
	return w
}

// Info summarises the catalogue.
func (c *Catalog) Info() Info {
	if c == nil {
		return Info{}
	}
	return Info{Version: c.version, Updated: c.updated, Models: len(c.entries), OverrideModels: c.override}
}
