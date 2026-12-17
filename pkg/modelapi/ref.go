package modelapi

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Catalog model references (ADR-151 §3, ADR-152 §3): owner/name follows the floating alias;
// owner/name@YYYY-MM-DD pins one dated revision.
var (
	ownerPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}$`)
	// ErrInvalidRef is a catalog reference that does not match the grammar.
	ErrInvalidRef = errors.New("modelapi: invalid model reference")
)

// RevisionLayout is how a revision id (its first UTC publication date) is written.
const RevisionLayout = "2006-01-02"

// CatalogRef is a parsed catalog reference. Revision is empty for the alias.
type CatalogRef struct {
	Model    string // owner/name
	Owner    string
	Name     string
	Revision string // YYYY-MM-DD or ""
}

// String writes the reference back.
func (r CatalogRef) String() string {
	if r.Revision == "" {
		return r.Model
	}
	return r.Model + "@" + r.Revision
}

// ParseCatalogRef parses owner/name[@YYYY-MM-DD], lower case only.
func ParseCatalogRef(s string) (CatalogRef, error) {
	model, revision, pinned := strings.Cut(s, "@")
	owner, name, ok := strings.Cut(model, "/")
	if !ok || !ownerPattern.MatchString(owner) || !idPattern.MatchString(name) {
		return CatalogRef{}, fmt.Errorf("%w: %q", ErrInvalidRef, s)
	}
	if pinned && !ValidRevisionID(revision) {
		return CatalogRef{}, fmt.Errorf("%w: revision %q is not a YYYY-MM-DD date", ErrInvalidRef, revision)
	}
	return CatalogRef{Model: model, Owner: owner, Name: name, Revision: revision}, nil
}

// ValidModelID reports whether id is a catalog model id, owner/name.
func ValidModelID(id string) bool {
	owner, name, ok := strings.Cut(id, "/")
	return ok && ownerPattern.MatchString(owner) && idPattern.MatchString(name)
}

// ValidRevisionID reports whether s is a real calendar date written YYYY-MM-DD.
func ValidRevisionID(s string) bool {
	t, err := time.Parse(RevisionLayout, s)
	return err == nil && t.Format(RevisionLayout) == s
}
