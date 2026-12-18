package modelapi

import (
	"slices"
	"strings"
)

// Licence classes (ADR-152 §5). Only commercial models may be opened with an API key or API
// grant, or deployed dedicated; the others are playground and benchmarks only.
const (
	LicenceCommercial    = "commercial"
	LicenceNeedsReview   = "needs_review"
	LicenceNonCommercial = "non_commercial"
)

// Error codes the catalog's licence and cost gates refuse with (ADR-151 §7.1), both 403.
const (
	ErrCodeNotLicensed    = "model_not_licensed_for_api"
	ErrCodePlaygroundOnly = "model_playground_only"
)

// permissiveLicences are commercial without review, when the repo's licence file agrees
// (user, 2026-12-17). Every other licence needs a reviewer.
var permissiveLicences = []string{"apache-2.0", "mit", "bsd-2-clause", "bsd-3-clause"}

// strictness orders the classes; a revision's class may only move up after publication,
// except by a recorded licence review of its release.
var strictness = map[string]int{LicenceCommercial: 0, LicenceNeedsReview: 1, LicenceNonCommercial: 2}

// ClassifyLicence sets a release's class at intake from its declared licence tag and the
// licence its repo's licence file was read as (empty when unknown).
func ClassifyLicence(declared, file string) string {
	declared, file = normLicence(declared), normLicence(file)
	if nonCommercial(declared) || nonCommercial(file) {
		return LicenceNonCommercial
	}
	if slices.Contains(permissiveLicences, declared) && file == declared {
		return LicenceCommercial
	}
	return LicenceNeedsReview
}

func normLicence(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// nonCommercial recognises known non-commercial terms, such as the CC-BY-NC family.
func nonCommercial(id string) bool {
	return strings.Contains(id, "-nc") || strings.Contains(id, "noncommercial") ||
		strings.Contains(id, "non-commercial") || strings.Contains(id, "research-only")
}

// ValidLicenceClass reports whether c is one of the three classes.
func ValidLicenceClass(c string) bool {
	_, ok := strictness[c]
	return ok
}

// StricterOrEqual reports whether class a is at least as strict as b.
func StricterOrEqual(a, b string) bool { return strictness[a] >= strictness[b] }

// Strictest returns the strictest of the classes given (commercial when none are).
func Strictest(classes ...string) string {
	out := LicenceCommercial
	for _, c := range classes {
		if strictness[c] > strictness[out] {
			out = c
		}
	}
	return out
}

// LicenceRefusal is the error code a session request gets from the licence gate, or "" when
// the class allows it. Only playground grants may open a model that is not commercial, and
// only when the operator allowed it in the playground.
func LicenceRefusal(class string, playgroundAllowed, playgroundGrant bool) string {
	if class == LicenceCommercial {
		return ""
	}
	if playgroundGrant && playgroundAllowed {
		return ""
	}
	return ErrCodeNotLicensed
}
