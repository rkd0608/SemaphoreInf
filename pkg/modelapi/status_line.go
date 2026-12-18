package modelapi

import "strings"

// Replica states the console shows (Plan 39 §9a): warm answers at once, cold starts on request.
const (
	ReplicaWarm = "warm"
	ReplicaCold = "cold"
)

// ColdStartNote is how long a cold model takes to start today (prod, about 20 minutes).
const ColdStartNote = "Starts on request (~20 min)"

// StatusInputs are what a model's status line is made from.
type StatusInputs struct {
	Tier     string
	Revision string
	Licence  string
	// LicenceOpen is whether the revision opens to the API (APIOpen).
	LicenceOpen bool
	TestMode    bool
	Replica     string
}

// StatusLine is the one line every model card, playground header and code snippet carries
// (Plan 39 §9a, ADR-152 §8), so the console never composes it itself.
func StatusLine(in StatusInputs) string {
	if in.Revision == "" {
		return "Coming soon"
	}
	var parts []string
	switch {
	case in.TestMode:
		return "Test model · CPU fake · free · revision " + in.Revision
	case in.Tier == TierTuned:
		parts = []string{"Tuned", "Semafore engine", "revision " + in.Revision}
	default:
		parts = []string{"Preview", "stock engine", "no SLA", "revision " + in.Revision, "may be withdrawn with 30 days' notice"}
	}
	if in.Licence != "" && in.Licence != LicenceCommercial {
		parts = append(parts, LicenceBadge(in.Licence, in.LicenceOpen))
	}
	if in.Replica == ReplicaCold {
		parts = append(parts, ColdStartNote)
	}
	return strings.Join(parts, " · ")
}

// LicenceBadge is the licence badge text for a class; "" when there is none. open is whether
// the revision opens to the API (APIOpen).
func LicenceBadge(class string, open bool) string {
	switch class {
	case "":
		return ""
	case LicenceCommercial:
		return "Commercial"
	case LicenceCommercialConditions:
		return "Commercial, with conditions"
	case LicenceNeedsAgreement:
		if open {
			return "Commercial, under a hosting agreement"
		}
		return "Playground and benchmarks only until a hosting agreement is signed"
	case LicenceNeedsReview:
		return "Licence under review: playground and benchmarks only"
	default:
		return "Non-commercial: playground and benchmarks only"
	}
}
