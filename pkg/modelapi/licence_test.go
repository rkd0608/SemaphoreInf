package modelapi

import "testing"

func TestClassifyLicence(t *testing.T) {
	cases := []struct {
		declared, file, want string
	}{
		{"apache-2.0", "apache-2.0", LicenceCommercial},
		{"Apache-2.0", "APACHE-2.0", LicenceCommercial},
		{"mit", "mit", LicenceCommercial},
		{"bsd-2-clause", "bsd-2-clause", LicenceCommercial},
		{"bsd-3-clause", "bsd-3-clause", LicenceCommercial},
		// The licence file must agree with the tag, or a reviewer decides.
		{"apache-2.0", "", LicenceNeedsReview},
		{"apache-2.0", "mit", LicenceNeedsReview},
		{"mit", "cc-by-nc-4.0", LicenceNonCommercial},
		// Every other licence needs review; known non-commercial terms start stricter.
		{"cc-by-4.0", "cc-by-4.0", LicenceNeedsReview},
		{"cc-by-nc-4.0", "cc-by-nc-4.0", LicenceNonCommercial},
		{"cc-by-nc-sa-4.0", "", LicenceNonCommercial},
		{"nvidia-open-model-license", "nvidia-open-model-license", LicenceNeedsReview},
		{"llama3.1", "llama3.1", LicenceNeedsReview},
		{"other", "other", LicenceNeedsReview},
		{"gpl-3.0", "gpl-3.0", LicenceNeedsReview},
		{"", "", LicenceNeedsReview},
	}
	for _, c := range cases {
		if got := ClassifyLicence(c.declared, c.file); got != c.want {
			t.Errorf("ClassifyLicence(%q, %q) = %q, want %q", c.declared, c.file, got, c.want)
		}
	}
}

func TestLicenceStrictness(t *testing.T) {
	if !StricterOrEqual(LicenceNonCommercial, LicenceCommercial) || !StricterOrEqual(LicenceNeedsReview, LicenceCommercial) ||
		!StricterOrEqual(LicenceNonCommercial, LicenceNeedsReview) || !StricterOrEqual(LicenceCommercial, LicenceCommercial) {
		t.Fatal("stricter classes must compare as stricter")
	}
	if StricterOrEqual(LicenceCommercial, LicenceNeedsReview) || StricterOrEqual(LicenceNeedsReview, LicenceNonCommercial) {
		t.Fatal("a looser class must not compare as stricter")
	}
	if got := Strictest(LicenceCommercial, LicenceNonCommercial, LicenceNeedsReview); got != LicenceNonCommercial {
		t.Fatalf("Strictest = %q", got)
	}
	order := []string{LicenceCommercial, LicenceCommercialConditions, LicenceNeedsAgreement, LicenceNeedsReview, LicenceNonCommercial}
	for i := 1; i < len(order); i++ {
		if !StricterOrEqual(order[i], order[i-1]) || StricterOrEqual(order[i-1], order[i]) {
			t.Fatalf("%s must be stricter than %s", order[i], order[i-1])
		}
	}
	if ValidLicenceClass("public") || !ValidLicenceClass(LicenceNeedsReview) || !ValidLicenceClass(LicenceNeedsAgreement) {
		t.Fatal("ValidLicenceClass")
	}
}

func TestAPIAccess(t *testing.T) {
	cases := []struct {
		class                    string
		agreement                bool // a signed agreement is recorded on the release
		playgroundAllowed, grant bool // grant: a playground grant rather than an API key
		want                     string
	}{
		{LicenceCommercial, false, false, false, ""},
		{LicenceCommercial, false, false, true, ""},
		{LicenceCommercialConditions, false, false, false, ""},
		{LicenceCommercialConditions, false, false, true, ""},
		{LicenceNeedsAgreement, false, false, false, ErrCodeNotLicensed},
		{LicenceNeedsAgreement, false, true, true, ""},
		{LicenceNeedsAgreement, false, false, true, ErrCodeNotLicensed},
		{LicenceNeedsAgreement, true, false, false, ""},
		{LicenceNonCommercial, false, true, false, ErrCodeNotLicensed},
		{LicenceNonCommercial, false, true, true, ""},
		{LicenceNonCommercial, false, false, true, ErrCodeNotLicensed},
		// An agreement opens only needs_agreement; other classes are reclassified first.
		{LicenceNonCommercial, true, false, false, ErrCodeNotLicensed},
		{LicenceNeedsReview, true, false, false, ErrCodeNotLicensed},
		{LicenceNeedsReview, false, false, true, ErrCodeNotLicensed},
		{LicenceNeedsReview, false, true, true, ""},
		{LicenceNeedsReview, false, true, false, ErrCodeNotLicensed},
	}
	for _, c := range cases {
		if got := LicenceRefusal(APIOpen(c.class, c.agreement), c.playgroundAllowed, c.grant); got != c.want {
			t.Errorf("%s agreement=%v playground=%v grant=%v: %q, want %q", c.class, c.agreement, c.playgroundAllowed, c.grant, got, c.want)
		}
	}
}

// Four classes decided from evidence (ADR-152 §5, amended 2026-12-17): a missing Hugging Face
// LICENSE file is no blocker when another official source carries the text; conflicts go to
// review.
func TestClassifyEvidence(t *testing.T) {
	gh := func(declared, text string) LicenceEvidence {
		return LicenceEvidence{Declared: declared, SourceKind: SourceGitHub, SourceLicence: text}
	}
	cases := []struct {
		name      string
		e         LicenceEvidence
		want      string
		conflicts int
	}{
		{"github apache", gh("apache-2.0", "apache-2.0"), LicenceCommercial, 0},
		{"licence page mit", LicenceEvidence{Declared: "MIT", SourceKind: SourceLabPage, SourceLicence: "mit"}, LicenceCommercial, 0},
		{"hf file", LicenceEvidence{Declared: "bsd-3-clause", SourceKind: SourceHFFile, SourceLicence: "bsd-3-clause"}, LicenceCommercial, 0},
		{"permissive fine-tune of permissive base", LicenceEvidence{Declared: "apache-2.0", SourceKind: SourceGitHub, SourceLicence: "apache-2.0", BaseModelLicence: "mit"}, LicenceCommercial, 0},
		{"no source", LicenceEvidence{Declared: "apache-2.0"}, LicenceNeedsReview, 1},
		{"sources disagree", gh("apache-2.0", "mit"), LicenceNeedsReview, 1},
		{"research wording", LicenceEvidence{Declared: "apache-2.0", SourceKind: SourceGitHub, SourceLicence: "apache-2.0", Narrowing: "released for research"}, LicenceNeedsReview, 1},
		{"non-commercial base", LicenceEvidence{Declared: "apache-2.0", SourceKind: SourceGitHub, SourceLicence: "apache-2.0", BaseModelLicence: "cc-by-nc-4.0"}, LicenceNeedsReview, 1},
		{"custom base", LicenceEvidence{Declared: "apache-2.0", SourceKind: SourceGitHub, SourceLicence: "apache-2.0", BaseModelLicence: "llama3.1"}, LicenceNeedsReview, 1},
		{"conditions licence", gh("cc-by-4.0", "cc-by-4.0"), LicenceNeedsReview, 0},
		{"nvidia", gh("nvidia-open-model-license", "nvidia-open-model-license"), LicenceNeedsReview, 0},
		{"non-commercial tag", gh("cc-by-nc-4.0", "cc-by-nc-4.0"), LicenceNonCommercial, 0},
		{"non-commercial text", gh("apache-2.0", "cc-by-nc-sa-4.0"), LicenceNonCommercial, 0},
	}
	for _, c := range cases {
		got, conflicts := ClassifyEvidence(c.e)
		if got != c.want || len(conflicts) != c.conflicts {
			t.Errorf("%s: %s %q, want %s with %d conflicts", c.name, got, conflicts, c.want, c.conflicts)
		}
	}
}

func TestLicenceBadges(t *testing.T) {
	cases := []struct {
		class string
		open  bool
		want  string
	}{
		{"", false, ""},
		{LicenceCommercial, true, "Commercial"},
		{LicenceCommercialConditions, true, "Commercial, with conditions"},
		{LicenceNeedsAgreement, true, "Commercial, under a hosting agreement"},
		{LicenceNeedsAgreement, false, "Playground and benchmarks only until a hosting agreement is signed"},
		{LicenceNeedsReview, false, "Licence under review: playground and benchmarks only"},
		{LicenceNonCommercial, false, "Non-commercial: playground and benchmarks only"},
	}
	for _, c := range cases {
		if got := LicenceBadge(c.class, c.open); got != c.want {
			t.Errorf("LicenceBadge(%s, %v) = %q, want %q", c.class, c.open, got, c.want)
		}
	}
}
