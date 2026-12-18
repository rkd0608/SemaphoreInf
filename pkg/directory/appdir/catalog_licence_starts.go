package appdir

import (
	"strings"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// catalogLicenceStart is a repo's starting position under ADR-152 §5 (amended 2026-12-17),
// applied at intake and to every licence record of the repo's releases.
type catalogLicenceStart struct {
	// Declared replaces an uninformative card tag (e.g. "other") with the card's licence_name.
	Declared string
	// Narrowing is card wording that narrows use; it keeps the release in review until a
	// recorded review settles it.
	Narrowing string
	// Family is the licence family the release waits under (commercial_conditions once the
	// family is approved and its template applied).
	Family string
	// Class is a starting class stricter than the evidence alone gives (needs_agreement).
	Class string
	// PlaygroundReason opens the release's models in the playground meanwhile.
	PlaygroundReason string
}

const startDecision = "user, 2026-12-17: adopt the four licence classes (ADR-152 §5)"

// catalogLicenceStarts are the starting positions ADR-152 §5 names, by lower-case repo.
// Qwen3-Omni, MiniCPM-o 4.5 and Qwen3-TTS need none: they are commercial once a record cites
// their official licence text.
var catalogLicenceStarts = map[string]catalogLicenceStart{
	// The card's machine tag reads "other"; its license_name is apache-2.0.
	"qwen/qwen3-omni-30b-a3b-instruct": {Declared: "apache-2.0"},
	"higurashi-ai/haru-4b":             {Narrowing: `the card calls it a "pretrained base model, released for research"`},
	"nvidia/personaplex-7b-v1": {Family: "nvidia-open-model-license",
		PlaygroundReason: startDecision + "; PersonaPlex is a playground and benchmark baseline pending its family review"},
	"kyutai/moshiko-pytorch-bf16": {Family: "cc-by-4.0",
		PlaygroundReason: startDecision + "; Moshi is open in the playground pending the CC-BY-4.0 family review"},
	"kyutai/moshika-pytorch-bf16": {Family: "cc-by-4.0",
		PlaygroundReason: startDecision + "; Moshi is open in the playground pending the CC-BY-4.0 family review"},
	// Fish's licence forbids any hosted service, the playground included, without a written
	// agreement, so it gets no playground reason.
	"fishaudio/realtime1-mini-thinker": {Class: modelapi.LicenceNeedsAgreement},
}

func licenceStart(repo string) catalogLicenceStart {
	return catalogLicenceStarts[strings.ToLower(strings.TrimSpace(repo))]
}

// joinNarrowing adds the starting position's narrowing wording to a record's.
func (st catalogLicenceStart) joinNarrowing(narrowing string) string {
	narrowing = strings.TrimSpace(narrowing)
	switch {
	case st.Narrowing == "" || strings.Contains(narrowing, st.Narrowing):
		return narrowing
	case narrowing == "":
		return st.Narrowing
	}
	return narrowing + "; " + st.Narrowing
}
