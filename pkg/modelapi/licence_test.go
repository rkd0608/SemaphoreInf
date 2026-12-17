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
	if ValidLicenceClass("public") || !ValidLicenceClass(LicenceNeedsReview) {
		t.Fatal("ValidLicenceClass")
	}
}

func TestAPIAccess(t *testing.T) {
	cases := []struct {
		class                    string
		playgroundAllowed, grant bool // grant: a playground grant rather than an API key
		want                     string
	}{
		{LicenceCommercial, false, false, ""},
		{LicenceCommercial, false, true, ""},
		{LicenceNonCommercial, true, false, ErrCodeNotLicensed},
		{LicenceNonCommercial, true, true, ""},
		{LicenceNonCommercial, false, true, ErrCodeNotLicensed},
		{LicenceNeedsReview, false, true, ErrCodeNotLicensed},
		{LicenceNeedsReview, true, true, ""},
		{LicenceNeedsReview, true, false, ErrCodeNotLicensed},
	}
	for _, c := range cases {
		if got := LicenceRefusal(c.class, c.playgroundAllowed, c.grant); got != c.want {
			t.Errorf("LicenceRefusal(%s, %v, %v) = %q, want %q", c.class, c.playgroundAllowed, c.grant, got, c.want)
		}
	}
}
