package policy

import (
	"errors"
	"slices"
	"strings"
)

var (
	// ErrModelNotAllowed means the requested name matches no allow entry.
	ErrModelNotAllowed = errors.New("policy: model not allowed")
	// ErrModelDenied means the requested name, or every resolved target, is denied.
	ErrModelDenied = errors.New("policy: model denied")
	// ErrMissingMetadata means a required x-gw-metadata key is absent or empty.
	ErrMissingMetadata = errors.New("policy: missing required metadata")
)

// MissingMetadataError lists the missing key names, never values.
type MissingMetadataError struct{ Keys []string } // sorted

// Error implements error.
func (e *MissingMetadataError) Error() string {
	return "policy: missing required metadata: " + strings.Join(e.Keys, ", ")
}

// Is reports whether target is ErrMissingMetadata.
func (e *MissingMetadataError) Is(target error) bool { return target == ErrMissingMetadata }

// CheckRequested applies the request-time checks to the name the caller sent.
//
//  1. allow: name must match an entry of every scope's allow list, else
//     ErrModelNotAllowed. Only the requested name is checked, so the targets
//     of an allowed alias need no entry (D5).
//  2. deny: a name matching a deny entry is ErrModelDenied. Checking the
//     requested name as well as the targets is a deliberate superset of D5.
//
// An allow failure takes precedence over a deny failure.
func (e *Effective) CheckRequested(name string) error {
	for _, l := range e.allows {
		if !matchAny(l.Patterns, name) {
			return ErrModelNotAllowed
		}
	}
	if matchAny(e.deny, name) {
		return ErrModelDenied
	}
	return nil
}

// TargetDenied reports whether a resolved target slug ("provider/model")
// matches a deny entry. The router calls it for every target it resolves,
// including those behind aliases and nested configs.
func (e *Effective) TargetDenied(slug string) bool { return matchAny(e.deny, slug) }

// FilterTargets returns the targets that survive deny, in order, plus the
// denied ones. When targets is non-empty and none survive, err is
// ErrModelDenied (D5: none left gives 403). With no targets it returns
// nil, nil, nil.
func (e *Effective) FilterTargets(targets []string) (kept, denied []string, err error) {
	if len(targets) == 0 {
		return nil, nil, nil
	}
	for _, t := range targets {
		if e.TargetDenied(t) {
			denied = append(denied, t)
		} else {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		return nil, denied, ErrModelDenied
	}
	return kept, denied, nil
}

// Listable implements the D5 listing rule for one name: it passes allow (when
// restricted) and not deny, and at least one of its targets survives deny.
// For a plain slug pass targets = []string{name}.
func (e *Effective) Listable(name string, targets []string) bool {
	if e.CheckRequested(name) != nil {
		return false
	}
	return slices.ContainsFunc(targets, func(t string) bool { return !e.TargetDenied(t) })
}

// CheckMetadata checks the parsed x-gw-metadata tags. A required key is
// missing when it is absent or its value is the empty string. It returns a
// *MissingMetadataError (errors.Is ErrMissingMetadata) or nil.
func (e *Effective) CheckMetadata(tags map[string]string) error {
	var missing []string
	for _, k := range e.required {
		if tags[k] == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return &MissingMetadataError{Keys: missing}
}
