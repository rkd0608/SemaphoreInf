package modelapi

import (
	"slices"
	"strings"
)

// Licence classes (ADR-152 §5, amended 2026-12-17: "adopt the four licence classes").
// commercial and commercial_conditions open with an API key or API grant and deploy dedicated;
// needs_agreement opens only once a signed agreement is recorded; non_commercial and the
// intake-only needs_review are playground and benchmarks only.
const (
	LicenceCommercial           = "commercial"
	LicenceCommercialConditions = "commercial_conditions"
	LicenceNeedsAgreement       = "needs_agreement"
	LicenceNeedsReview          = "needs_review"
	LicenceNonCommercial        = "non_commercial"
)

// Licence-text sources a licence record may cite (ADR-152 §5 "Evidence, not file presence").
const (
	SourceHFFile   = "hf_file"  // the Hugging Face repo's LICENSE file
	SourceGitHub   = "github"   // the publisher's official GitHub repo at a pinned commit
	SourceLabPage  = "lab_page" // the lab's licence page
	SourceSemafore = "semafore" // Semafore's own code (the CPU test models)
)

// Error codes the catalog's licence and cost gates refuse with (ADR-151 §7.1), both 403.
const (
	ErrCodeNotLicensed    = "model_not_licensed_for_api"
	ErrCodePlaygroundOnly = "model_playground_only"
)

// permissiveLicences are commercial from the evidence checklist alone; an operator (including
// an agent) may set the class.
var permissiveLicences = []string{"apache-2.0", "mit", "bsd-2-clause", "bsd-3-clause"}

// strictness orders the classes, loosest first; a model's class is the strictest of its
// serving revisions'.
var strictness = map[string]int{
	LicenceCommercial: 0, LicenceCommercialConditions: 1, LicenceNeedsAgreement: 2,
	LicenceNeedsReview: 3, LicenceNonCommercial: 4,
}

// LicenceEvidence is what a licence record states about a release.
type LicenceEvidence struct {
	Declared         string // the tag (or licence_name) on the model card
	SourceKind       string // where the licence text was read; "" when none is recorded
	SourceLicence    string // the licence the source's text is
	BaseModelLicence string // the base model's licence when the model is a fine-tune
	Narrowing        string // card wording that narrows use, e.g. "released for research"
}

// ClassifyEvidence decides the class the evidence supports, with the conflicts that send it to
// review. Known non-commercial terms are non_commercial; a permissive licence whose official
// text agrees and has no conflict is commercial; anything else is needs_review until a licence
// family's template or an agreement is applied.
func ClassifyEvidence(e LicenceEvidence) (string, []string) {
	declared, text, base := NormLicence(e.Declared), NormLicence(e.SourceLicence), NormLicence(e.BaseModelLicence)
	if nonCommercial(declared) || nonCommercial(text) {
		return LicenceNonCommercial, nil
	}
	var conflicts []string
	switch {
	case e.SourceKind == "" || text == "":
		conflicts = append(conflicts, "no official licence text is recorded")
	case text != declared:
		conflicts = append(conflicts, "the licence text ("+text+") disagrees with the declared licence ("+declared+")")
	}
	if strings.TrimSpace(e.Narrowing) != "" {
		conflicts = append(conflicts, "the card narrows use: "+strings.TrimSpace(e.Narrowing))
	}
	switch {
	case base == "" || base == declared || slices.Contains(permissiveLicences, base):
	case nonCommercial(base):
		conflicts = append(conflicts, "the base model's licence ("+base+") is non-commercial")
	default:
		conflicts = append(conflicts, "the base model's licence ("+base+") needs review")
	}
	if len(conflicts) == 0 && slices.Contains(permissiveLicences, declared) {
		return LicenceCommercial, nil
	}
	return LicenceNeedsReview, conflicts
}

// ClassifyLicence sets a release's class at intake from its declared licence and the licence
// its Hugging Face LICENSE file was read as ("" when the repo has none).
func ClassifyLicence(declared, file string) string {
	e := LicenceEvidence{Declared: declared, SourceLicence: file}
	if strings.TrimSpace(file) != "" {
		e.SourceKind = SourceHFFile
	}
	class, _ := ClassifyEvidence(e)
	return class
}

// NormLicence is a licence id as the catalog compares it.
func NormLicence(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// nonCommercial recognises known non-commercial terms, such as the CC-BY-NC family.
func nonCommercial(id string) bool {
	return strings.Contains(id, "-nc") || strings.Contains(id, "noncommercial") ||
		strings.Contains(id, "non-commercial") || strings.Contains(id, "research-only")
}

// ValidLicenceClass reports whether c is one of the classes.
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

// APIOpen reports whether a revision of this class opens with an API key or API grant;
// agreement is whether a signed agreement is recorded on its release.
func APIOpen(class string, agreement bool) bool {
	switch class {
	case LicenceCommercial, LicenceCommercialConditions:
		return true
	case LicenceNeedsAgreement:
		return agreement
	}
	return false
}

// LicenceRefusal is the error code a session request gets from the licence gate, or "" when it
// may open. A model closed to the API opens only to a playground grant, and only when the
// operator allowed it in the playground.
func LicenceRefusal(apiOpen, playgroundAllowed, playgroundGrant bool) string {
	if apiOpen || (playgroundGrant && playgroundAllowed) {
		return ""
	}
	return ErrCodeNotLicensed
}
