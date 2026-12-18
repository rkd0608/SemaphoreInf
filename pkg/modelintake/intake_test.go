package modelintake

import (
	"errors"
	"github.com/semaphoreinf/platform/pkg/modelintake/intaketest"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestInspectBuildsReleaseRecordsFromRecordedHubMetadata(t *testing.T) {
	cases := []struct {
		repo, sha, modality, licence, gated, base string
		size, params, likes, downloads            int64
		cardReadable                              bool
	}{
		{qwenRepo, qwenSHA, "speech_to_speech", "apache-2.0", "", "", 70530595574, 35259818545, 1069, 308587, true},
		{minicpm, minicpmSH, "speech_to_speech", "apache-2.0", "", "", 20048635820, 9371787666, 1217, 144125, true},
		{haruRepo, haruSHA, "speech_to_speech", "apache-2.0", "", "", 10560190159, 5270000897, 1475, 19234, true},
		{ppRepo, ppSHA, "speech_to_speech", "nvidia-open-model-license", "auto", "kyutai/moshiko-pytorch-bf16", 17135667560, 8371408896, 3079, 313323, false},
	}
	f := newFixtures(t)
	c := testClients(f)
	for _, tc := range cases {
		t.Run(tc.repo, func(t *testing.T) {
			in, err := Inspect(t.Context(), c, tc.repo)
			if err != nil {
				t.Fatal(err)
			}
			r := in.Release
			if r.Source != "huggingface" || r.Repo != tc.repo || r.Revision != tc.sha || r.Modality != tc.modality {
				t.Fatalf("release = %+v", r)
			}
			if r.LicenceID != tc.licence || r.LicenceFileID != "" || r.Gated != (tc.gated != "") {
				t.Fatalf("licence fields = %q %q gated=%v", r.LicenceID, r.LicenceFileID, r.Gated)
			}
			if *r.SizeBytes != tc.size || *r.Parameters != tc.params || *r.Likes != tc.likes || *r.Downloads30d != tc.downloads {
				t.Fatalf("numbers = size %d params %d likes %d downloads %d", *r.SizeBytes, *r.Parameters, *r.Likes, *r.Downloads30d)
			}
			o := in.Observation
			if o.HasLicenceFile || o.GatedMode != tc.gated || strings.Join(o.BaseModels, ",") != tc.base || o.WeightsDigest == "" {
				t.Fatalf("observation = %+v", o)
			}
			if (in.Card != "") != tc.cardReadable || (tc.cardReadable == (in.CardErr != "")) {
				t.Fatalf("card readable = %v, err %q", in.Card != "", in.CardErr)
			}
		})
	}
	for _, u := range f.URLs() {
		if strings.Contains(u, "/resolve/") || strings.HasSuffix(u, ".safetensors") {
			t.Fatalf("intake asked for weights: %s", u)
		}
	}
}

func TestQwenDeclaredLicenceComesFromLicenseNameWhenTagIsOther(t *testing.T) {
	in, err := Inspect(t.Context(), testClients(newFixtures(t)), qwenRepo)
	if err != nil {
		t.Fatal(err)
	}
	if in.Observation.LicenceTag != "other" || in.Observation.LicenceName != "apache-2.0" || in.Release.LicenceID != "apache-2.0" {
		t.Fatalf("observation %+v release licence %q", in.Observation, in.Release.LicenceID)
	}
}

func TestModalityMapping(t *testing.T) {
	cases := []struct {
		tag  string
		tags []string
		want string
	}{
		{"audio-to-audio", nil, "speech_to_speech"},
		{"text-to-speech", nil, "speech"},
		{"automatic-speech-recognition", nil, "speech_recognition"},
		{"any-to-any", []string{"text-to-audio"}, "speech_to_speech"},
		{"any-to-any", []string{"full-duplex"}, "speech_to_speech"},
		{"any-to-any", []string{"image-generation"}, ""},
		{"text-generation", nil, ""},
		{"image-to-video", []string{"world-model"}, "world_model"},
	}
	for _, tc := range cases {
		if got := Modality(tc.tag, tc.tags); got != tc.want {
			t.Errorf("Modality(%q, %v) = %q, want %q", tc.tag, tc.tags, got, tc.want)
		}
	}
}

func TestDryRunModelsGetTheExpectedProposals(t *testing.T) {
	c := testClients(newFixtures(t))
	cases := []struct {
		repo, class, family string
		reason              string // a substring of the reasons
	}{
		{qwenRepo, ClassCommercial, "", "github.com/QwenLM/Qwen3-Omni"},
		{minicpm, ClassCommercial, "", "github.com/OpenBMB/MiniCPM-V"},
		{haruRepo, ClassNeedsReview, "", "released for research"},
		{ppRepo, ClassCommercialConditions, "nvidia-open-model-license", "nvidia-open-model-license"},
	}
	for _, tc := range cases {
		t.Run(tc.repo, func(t *testing.T) {
			in, err := Inspect(t.Context(), c, tc.repo)
			if err != nil {
				t.Fatal(err)
			}
			ev, err := CollectEvidence(t.Context(), c, in)
			if err != nil {
				t.Fatal(err)
			}
			p := Propose(ev, DefaultFamilies())
			if p.Class != tc.class || p.Family != tc.family {
				t.Fatalf("proposal %s/%s, want %s/%s; reasons %q conflicts %q", p.Class, p.Family, tc.class, tc.family, p.Reasons, p.Conflicts)
			}
			if !strings.Contains(strings.Join(append(p.Reasons, p.Conflicts...), "\n"), tc.reason) {
				t.Fatalf("reasons %q conflicts %q lack %q", p.Reasons, p.Conflicts, tc.reason)
			}
			if ev.TextSource.URL == "" || len(ev.TextSource.SHA256) != 64 || p.EvidenceSHA256 == "" {
				t.Fatalf("text source %+v, evidence hash %q", ev.TextSource, p.EvidenceSHA256)
			}
		})
	}
}

func TestEvidencePinsTheGitHubLicenceAtACommit(t *testing.T) {
	c := testClients(newFixtures(t))
	in, err := Inspect(t.Context(), c, haruRepo)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := CollectEvidence(t.Context(), c, in)
	if err != nil {
		t.Fatal(err)
	}
	ts := ev.TextSource
	if ts.Kind != SourceGitHub || ts.PinnedRef != "91b2450779f1afdf1a877d7e3ff08c519ab50995" || ts.SPDX != "apache-2.0" ||
		ts.URL != "https://github.com/higurashi-ai/Haru/blob/91b2450779f1afdf1a877d7e3ff08c519ab50995/LICENSE" {
		t.Fatalf("text source = %+v", ts)
	}
	if len(ev.Narrowing) != 2 || ev.Narrowing[0].Phrase != "released for research" {
		t.Fatalf("narrowing = %+v", ev.Narrowing)
	}
}

func TestPersonaPlexEvidenceRecordsTheLabPageAndTheBaseModel(t *testing.T) {
	c := testClients(newFixtures(t))
	in, err := Inspect(t.Context(), c, ppRepo)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := CollectEvidence(t.Context(), c, in)
	if err != nil {
		t.Fatal(err)
	}
	if ev.TextSource.Kind != SourceLabPage || !strings.HasPrefix(ev.TextSource.URL, "https://www.nvidia.com/") {
		t.Fatalf("text source = %+v", ev.TextSource)
	}
	if len(ev.BaseModels) != 1 || ev.BaseModels[0].Repo != "kyutai/moshiko-pytorch-bf16" || ev.BaseModels[0].Declared != "cc-by-4.0" ||
		ev.BaseModels[0].Revision != "2bfc9ae6e89079a5cc7ed2a68436010d91a3d289" {
		t.Fatalf("base models = %+v", ev.BaseModels)
	}
	if ev.CardReadable || !slices.ContainsFunc(ev.Problems, func(s string) bool { return strings.Contains(s, "gated") }) {
		t.Fatalf("card readable %v problems %q", ev.CardReadable, ev.Problems)
	}
	p := Propose(ev, DefaultFamilies())
	if !slices.Equal(p.Families, []string{"nvidia-open-model-license", "cc-by-4.0"}) {
		t.Fatalf("families = %q", p.Families)
	}
}

func TestProposeRules(t *testing.T) {
	apache := TextSource{Kind: SourceGitHub, URL: "https://github.com/o/r/blob/x/LICENSE", SPDX: "apache-2.0", SHA256: strings.Repeat("a", 64)}
	mit := apache
	mit.SPDX = "mit"
	page := TextSource{Kind: SourceLabPage, URL: "https://example.com/licence", SHA256: strings.Repeat("b", 64), Markers: []string{"Example Community License"}}
	cases := []struct {
		name  string
		ev    Evidence
		class string
	}{
		{"permissive with agreeing source", Evidence{Declared: "apache-2.0", TextSource: apache, CardReadable: true}, ClassCommercial},
		{"sources disagree", Evidence{Declared: "apache-2.0", TextSource: mit, CardReadable: true}, ClassNeedsReview},
		{"no official text", Evidence{Declared: "apache-2.0", CardReadable: true}, ClassNeedsReview},
		{"declared non-commercial", Evidence{Declared: "cc-by-nc-4.0", CardReadable: true}, ClassNonCommercial},
		{"non-commercial base", Evidence{Declared: "apache-2.0", TextSource: apache, CardReadable: true,
			BaseModels: []BaseLicence{{Repo: "a/b", Declared: "cc-by-nc-4.0"}}}, ClassNeedsReview},
		{"unreadable base", Evidence{Declared: "apache-2.0", TextSource: apache, CardReadable: true,
			BaseModels: []BaseLicence{{Repo: "a/b", Problem: "not found"}}}, ClassNeedsReview},
		{"conditional base makes it conditional", Evidence{Declared: "apache-2.0", TextSource: apache, CardReadable: true,
			BaseModels: []BaseLicence{{Repo: "a/b", Declared: "cc-by-4.0"}}}, ClassCommercialConditions},
		{"gated permissive", Evidence{Declared: "mit", TextSource: mit, CardReadable: true, Gated: "manual"}, ClassNeedsReview},
		{"narrowing wording", Evidence{Declared: "mit", TextSource: mit, CardReadable: true, Narrowing: []Narrowing{{Phrase: "non-commercial"}}}, ClassNeedsReview},
		{"permissive but card unread", Evidence{Declared: "mit", TextSource: mit}, ClassNeedsReview},
		{"unknown other", Evidence{Declared: "other", TextSource: page, CardReadable: true}, ClassNeedsReview},
		{"needs agreement family", Evidence{Declared: "example-hosting-licence", TextSource: page, CardReadable: true}, ClassNeedsAgreement},
		{"family page missing its title", Evidence{Declared: "nvidia-open-model-license", CardReadable: true,
			TextSource: TextSource{Kind: SourceLabPage, URL: "https://www.nvidia.com/x", SHA256: strings.Repeat("c", 64)}}, ClassNeedsReview},
	}
	fams := append(DefaultFamilies(), Family{ID: "example-hosting", Class: ClassNeedsAgreement,
		Names: []string{"example-hosting-licence"}, Marker: "Example Community License"})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if p := Propose(tc.ev, fams); p.Class != tc.class {
				t.Fatalf("class %s, want %s; reasons %q conflicts %q", p.Class, tc.class, p.Reasons, p.Conflicts)
			}
		})
	}
}

func TestEvidenceHashIsStableAndIgnoresCollectionTime(t *testing.T) {
	ev := Evidence{Declared: "mit", CardReadable: true}
	a := Propose(ev, nil).EvidenceSHA256
	ev.CollectedAt = ev.CollectedAt.AddDate(0, 0, 1)
	if b := Propose(ev, nil).EvidenceSHA256; a != b || len(a) != 64 {
		t.Fatalf("hashes %q %q", a, b)
	}
}

func TestHubClientRefusesOffHostPaginationAndMapsGated(t *testing.T) {
	f := newFixtures(t)
	h := http.Header{}
	h.Set("Link", `<https://evil.example/api/models?cursor=x>; rel="next"`)
	f.Extra["https://huggingface.co/api/models"] = intaketest.Reply{Body: `[]`, Header: h}
	c := testClients(f)
	if _, _, err := c.HF.List(t.Context(), ListQuery{PipelineTag: "audio-to-audio"}, ""); err == nil || !strings.Contains(err.Error(), "off the Hub") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := c.HF.List(t.Context(), ListQuery{}, "https://evil.example/api/models"); err == nil {
		t.Fatal("foreign cursor accepted")
	}
	if _, err := c.HF.Card(t.Context(), ppRepo, ppSHA); !errors.Is(err, ErrGated) {
		t.Fatalf("err = %v", err)
	}
	if _, err := c.HF.Model(t.Context(), "../etc/passwd"); err == nil {
		t.Fatal("bad repo id accepted")
	}
}

func TestHubClientRetriesTooManyRequests(t *testing.T) {
	f := newFixtures(t)
	tr := &flakyTransport{next: f, fail: 1}
	h := NewHF("", &http.Client{Transport: tr}, fastLimiter())
	if _, err := h.Model(t.Context(), haruRepo); err != nil {
		t.Fatal(err)
	}
	if tr.calls != 2 {
		t.Fatalf("calls = %d", tr.calls)
	}
}

type flakyTransport struct {
	next        http.RoundTripper
	fail, calls int
}

func (f *flakyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls++
	if f.calls <= f.fail {
		h := http.Header{}
		h.Set("Retry-After", "1")
		return respond(http.StatusTooManyRequests, "slow down", h), nil
	}
	return f.next.RoundTrip(r)
}
