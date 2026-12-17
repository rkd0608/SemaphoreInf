package realtime

import (
	"regexp"
	"strings"
	"time"
)

// RefKind says which form of model reference was given (ADR-151 §3).
type RefKind int

const (
	// RefCatalog is owner/name[@YYYY-MM-DD]: a catalog model (ADR-152).
	RefCatalog RefKind = iota + 1
	// RefApp is a bare app name, resolvable only by the app's own org.
	RefApp
)

func (k RefKind) String() string {
	switch k {
	case RefCatalog:
		return "catalog"
	case RefApp:
		return "app"
	}
	return "invalid"
}

// ModelRef is a parsed model reference. Raw is the reference exactly as the caller gave it.
type ModelRef struct {
	Raw  string
	Kind RefKind
	// Owner and Name are set for catalog refs.
	Owner, Name string
	// Revision is the pinned revision date (YYYY-MM-DD) of a catalog ref, or "" for the
	// floating alias.
	Revision string
	// App is set for app refs.
	App string
}

// Alias is the catalog ref without its pinned revision ("owner/name"), or the app name.
func (r ModelRef) Alias() string {
	if r.Kind == RefCatalog {
		return r.Owner + "/" + r.Name
	}
	return r.App
}

// Pinned reports whether a catalog ref names a dated revision.
func (r ModelRef) Pinned() bool { return r.Kind == RefCatalog && r.Revision != "" }

var (
	ownerPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}$`)
	namePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)
	datePattern  = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	// appPattern is appspec.ValidName's grammar, repeated so this package has no dependencies.
	appPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// MaxRefLength bounds a reference before any pattern runs: 39 + 1 + 64 + 1 + 10.
const MaxRefLength = 115

// ParseModelRef parses a model reference per ADR-151 §3. Lower case only. A reference that
// matches neither form returns ErrInvalidModel.
func ParseModelRef(raw string) (ModelRef, error) {
	if raw == "" || len(raw) > MaxRefLength {
		return ModelRef{}, ErrInvalidModel
	}
	owner, rest, catalog := strings.Cut(raw, "/")
	if !catalog {
		if !appPattern.MatchString(raw) {
			return ModelRef{}, ErrInvalidModel
		}
		return ModelRef{Raw: raw, Kind: RefApp, App: raw}, nil
	}
	name, revision, pinned := strings.Cut(rest, "@")
	if !ownerPattern.MatchString(owner) || !namePattern.MatchString(name) {
		return ModelRef{}, ErrInvalidModel
	}
	if pinned {
		if !datePattern.MatchString(revision) {
			return ModelRef{}, ErrInvalidModel
		}
		if _, err := time.Parse(time.DateOnly, revision); err != nil {
			return ModelRef{}, ErrInvalidModel
		}
	}
	return ModelRef{Raw: raw, Kind: RefCatalog, Owner: owner, Name: name, Revision: revision}, nil
}
