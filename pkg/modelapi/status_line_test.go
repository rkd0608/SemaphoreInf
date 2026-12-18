package modelapi

import "testing"

func TestStatusLine(t *testing.T) {
	cases := []struct {
		name string
		in   StatusInputs
		want string
	}{
		{"preview", StatusInputs{Tier: TierPreview, Revision: "2026-12-17", Licence: LicenceCommercial, Replica: ReplicaWarm},
			"Preview · stock engine · no SLA · revision 2026-12-17 · may be withdrawn with 30 days' notice"},
		{"cold preview", StatusInputs{Tier: TierPreview, Revision: "2026-12-17", Licence: LicenceCommercial, Replica: ReplicaCold},
			"Preview · stock engine · no SLA · revision 2026-12-17 · may be withdrawn with 30 days' notice · Starts on request (~20 min)"},
		{"tuned", StatusInputs{Tier: TierTuned, Revision: "2026-12-17", Licence: LicenceCommercial, Replica: ReplicaWarm},
			"Tuned · Semafore engine · revision 2026-12-17"},
		{"non-commercial", StatusInputs{Tier: TierPreview, Revision: "2026-12-17", Licence: LicenceNeedsReview, Replica: ReplicaWarm},
			"Preview · stock engine · no SLA · revision 2026-12-17 · may be withdrawn with 30 days' notice · Non-commercial: playground and benchmarks only"},
		{"test model", StatusInputs{Tier: TierTuned, Revision: "2026-12-17", Licence: LicenceCommercial, TestMode: true, Replica: ReplicaCold},
			"Test model · CPU fake · free · revision 2026-12-17"},
		{"no revision", StatusInputs{}, "Coming soon"},
	}
	for _, c := range cases {
		if got := StatusLine(c.in); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestLicenceBadge(t *testing.T) {
	if LicenceBadge(LicenceCommercial) != "Commercial" || LicenceBadge(LicenceNonCommercial) != "Non-commercial: playground and benchmarks only" ||
		LicenceBadge(LicenceNeedsReview) != "Non-commercial: playground and benchmarks only" || LicenceBadge("") != "" {
		t.Fatal("badges")
	}
}
