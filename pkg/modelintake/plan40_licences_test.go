package modelintake

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
	textSHA   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// The findings of 2026-12-18, locked: a change to a class must come with new evidence.
func TestPlan40LicenceClasses(t *testing.T) {
	want := map[string]struct {
		class, remedy string
		review        bool
	}{
		"overworld/waypoint-1.5-1b":        {ClassCommercial, "", true},
		"riemann-dynamics/matrix-game-3.5": {ClassNonCommercial, ClassCommercial, true},
		"skywork/matrix-game-2.0":          {ClassCommercialConditions, "", true},
		"soul-ailab/soulx-flashhead-lite":  {ClassNonCommercial, ClassCommercial, true},
		"tmelyralab/musetalk-1.5":          {ClassNeedsReview, ClassCommercialConditions, true},
		"antgroup/ditto-talkinghead":       {ClassNonCommercial, ClassCommercial, true},
	}
	recs := Plan40LicenceRecords()
	if len(recs) != len(want) {
		t.Fatalf("%d records, want %d", len(recs), len(want))
	}
	for _, r := range recs {
		w, ok := want[r.Model]
		if !ok {
			t.Errorf("unexpected record %s", r.Model)
			continue
		}
		if r.Class != w.class || r.RemedyClass != w.remedy || r.NeedsReview != w.review {
			t.Errorf("%s: class %s remedy %q review %v, want %s %q %v", r.Model, r.Class, r.RemedyClass, r.NeedsReview, w.class, w.remedy, w.review)
		}
	}
	nc := Plan40NonCommercial()
	if !slices.Equal(nc, []string{"riemann-dynamics/matrix-game-3.5", "soul-ailab/soulx-flashhead-lite", "antgroup/ditto-talkinghead"}) {
		t.Fatalf("non-commercial = %v", nc)
	}
}

// Every record is a well-formed ADR-152 §5 record: dated, pinned, class from its components.
func TestPlan40LicenceRecordsAreWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range Plan40LicenceRecords() {
		if seen[r.Model] {
			t.Errorf("duplicate %s", r.Model)
		}
		seen[r.Model] = true
		switch {
		case !commitSHA.MatchString(r.Revision) || r.Evidence.Revision != r.Revision || r.Evidence.Repo != r.Repo:
			t.Errorf("%s: release not pinned to a commit: %q", r.Model, r.Revision)
		case r.CollectedAt.IsZero() || r.CollectedBy == "" || r.Reviewed:
			t.Errorf("%s: an agent's record is dated, attributed and unreviewed", r.Model)
		case !ValidClass(r.Class) || r.Class != r.BindingClass():
			t.Errorf("%s: class %s, binding components say %s", r.Model, r.Class, r.BindingClass())
		case len(r.Conflicts) > 0 && !r.NeedsReview:
			t.Errorf("%s: conflicts without a review flag", r.Model)
		case (r.Class == ClassNonCommercial || r.Class == ClassNeedsReview) != (r.Remedy != "" && r.RemedyClass != ""):
			t.Errorf("%s: a stopped model needs a remedy and only then (remedy %q)", r.Model, r.Remedy)
		case r.RemedyClass != "" && (!ValidClass(r.RemedyClass) || stricter(r.RemedyClass, r.Class) != r.Class):
			t.Errorf("%s: a remedy may only loosen the class: %s -> %s", r.Model, r.Class, r.RemedyClass)
		}
		roles := map[string]bool{}
		for _, c := range r.Components {
			roles[c.Role] = true
			s := c.Source
			if !ValidClass(c.Class) || c.Name == "" || c.Licence == "" || !strings.HasPrefix(s.URL, "https://") {
				t.Errorf("%s/%s: incomplete component %+v", r.Model, c.Name, c)
			}
			if (s.Kind == SourceHFFile || s.Kind == SourceGitHub) && (!commitSHA.MatchString(s.PinnedRef) || !strings.Contains(s.URL, s.PinnedRef)) {
				t.Errorf("%s/%s: source not pinned to a commit: %s", r.Model, c.Name, s.URL)
			}
			if s.SHA256 != "" && (!textSHA.MatchString(s.SHA256) || s.Bytes <= 0) {
				t.Errorf("%s/%s: text hash %q, %d bytes", r.Model, c.Name, s.SHA256, s.Bytes)
			}
		}
		if !roles[RoleWeights] {
			t.Errorf("%s: no weights component", r.Model)
		}
	}
}

// The release's own evidence, run through the intake's Propose, never yields a looser class
// than the component record: the record can only add strictness (or send it to review).
func TestPlan40RecordsAreNoLooserThanIntake(t *testing.T) {
	for _, r := range Plan40LicenceRecords() {
		p := Propose(r.Evidence, DefaultFamilies())
		if p.Class == ClassNeedsReview {
			if !r.NeedsReview {
				t.Errorf("%s: intake proposes review (%v) but the record has no review flag", r.Model, p.Conflicts)
			}
			continue
		}
		if stricter(r.Class, p.Class) != r.Class {
			t.Errorf("%s: record %s is looser than the intake's %s", r.Model, r.Class, p.Class)
		}
	}
}

// Plan 40 §B: no InsightFace model in a commercial path, and the face, VAE, audio and depth
// components are all checked where the model has them.
func TestPlan40NoInsightFaceInACommercialRecord(t *testing.T) {
	for _, r := range Plan40LicenceRecords() {
		for _, c := range r.Components {
			if c.Binding && strings.Contains(strings.ToLower(c.Name), "insightface") && r.Class != ClassNonCommercial {
				t.Errorf("%s: InsightFace %q in a %s record", r.Model, c.Name, r.Class)
			}
		}
	}
}
