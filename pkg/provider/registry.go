package provider

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// Factory returns a new, unconfigured Provider. Factories are called once by
// Register (to read the manifest) and once per New, so they must be cheap and
// side-effect free.
type Factory func() Provider

// Registry maps provider type ids to factories. It is written during init()
// and read afterwards; the lock keeps tests that register at run time race-free.
type Registry struct {
	mu        sync.RWMutex
	factories map[string]Factory
	manifests map[string]Manifest
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{factories: map[string]Factory{}, manifests: map[string]Manifest{}}
}

// Register validates the manifest of f() and adds f under its ID. A duplicate
// ID or an invalid manifest is an error.
func (r *Registry) Register(f Factory) error {
	if f == nil {
		return errors.New("provider: nil factory")
	}
	p := f()
	if p == nil {
		return errors.New("provider: factory returned nil")
	}
	m := p.Manifest()
	if err := m.Validate(); err != nil {
		return fmt.Errorf("provider: register %q: %w", m.ID, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.factories[m.ID]; dup {
		return fmt.Errorf("provider: duplicate provider id %q", m.ID)
	}
	r.factories[m.ID] = f
	r.manifests[m.ID] = m.clone()
	return nil
}

// New returns a fresh instance for a provider type (store.Provider.Type), or
// ErrUnknownProvider.
func (r *Registry) New(id string) (Provider, error) {
	r.mu.RLock()
	f, ok := r.factories[id]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownProvider, id)
	}
	return f(), nil
}

// Manifest returns a copy of the manifest registered for id.
func (r *Registry) Manifest(id string) (Manifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.manifests[id]
	if !ok {
		return Manifest{}, false
	}
	return m.clone(), true
}

// Manifests returns copies of every registered manifest, sorted by ID.
func (r *Registry) Manifests() []Manifest {
	r.mu.RLock()
	out := make([]Manifest, 0, len(r.manifests))
	for _, m := range r.manifests {
		out = append(out, m.clone())
	}
	r.mu.RUnlock()
	slices.SortFunc(out, func(a, b Manifest) int { return strings.Compare(a.ID, b.ID) })
	return out
}

var defaultRegistry = NewRegistry()

// Default returns the process-wide registry that adapters fill from init().
func Default() *Registry { return defaultRegistry }

// Register adds f to the Default registry and panics on error. It is meant
// for init(): a bad manifest or a duplicate ID is a programming error caught
// at startup, never on a request path.
func Register(f Factory) {
	if err := defaultRegistry.Register(f); err != nil {
		panic(err)
	}
}

// New returns a fresh instance from the Default registry.
func New(id string) (Provider, error) { return defaultRegistry.New(id) }
