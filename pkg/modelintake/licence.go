package modelintake

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The four licence classes of ADR-152 §5, plus the intake-only needs_review.
const (
	ClassCommercial           = "commercial"
	ClassCommercialConditions = "commercial_conditions"
	ClassNeedsAgreement       = "needs_agreement"
	ClassNonCommercial        = "non_commercial"
	ClassNeedsReview          = "needs_review"
)

var classRank = map[string]int{ClassCommercial: 0, ClassCommercialConditions: 1, ClassNeedsAgreement: 2,
	ClassNeedsReview: 3, ClassNonCommercial: 4}

// ValidClass reports whether c is one of the five classes.
func ValidClass(c string) bool { _, ok := classRank[c]; return ok }

func stricter(a, b string) string {
	if classRank[b] > classRank[a] {
		return b
	}
	return a
}

var permissive = []string{"apache-2.0", "mit", "bsd-2-clause", "bsd-3-clause"}

func nonCommercialID(id string) bool {
	return strings.Contains(id, "-nc") || strings.Contains(id, "noncommercial") ||
		strings.Contains(id, "non-commercial") || strings.Contains(id, "research-only")
}

// Source kinds of a licence text (ADR-152 §5, in order of preference).
const (
	SourceHFFile  = "hf_licence_file"
	SourceGitHub  = "github"
	SourceLabPage = "lab_page"
)

// TextSource is where the licence text was read, pinned.
type TextSource struct {
	Kind      string   `json:"kind"`
	URL       string   `json:"url"`
	PinnedRef string   `json:"pinned_ref,omitempty"` // a commit SHA for hf_licence_file and github
	Path      string   `json:"path,omitempty"`
	SPDX      string   `json:"spdx,omitempty"` // identified from the text, when it is a standard licence
	SHA256    string   `json:"sha256"`
	Bytes     int      `json:"bytes"`
	Markers   []string `json:"markers,omitempty"` // family titles found in the text
	FoundBy   string   `json:"found_by"`
}

// BaseLicence is the declared licence of a model this one was fine-tuned from.
type BaseLicence struct {
	Repo     string `json:"repo"`
	Revision string `json:"revision,omitempty"`
	Declared string `json:"declared,omitempty"`
	Problem  string `json:"problem,omitempty"`
}

// Narrowing is card wording that narrows the licence (e.g. "released for research").
type Narrowing struct {
	Phrase  string `json:"phrase"`
	Excerpt string `json:"excerpt"`
	Where   string `json:"where"`
}

// Evidence is the dated licence record's content (ADR-152 §5) before a class is decided.
type Evidence struct {
	CollectedAt  time.Time     `json:"collected_at"`
	Repo         string        `json:"repo"`
	Revision     string        `json:"revision"`
	DeclaredTag  string        `json:"declared_tag"`
	DeclaredName string        `json:"declared_name,omitempty"`
	DeclaredLink string        `json:"declared_link,omitempty"`
	Declared     string        `json:"declared"`
	HFFiles      []string      `json:"hf_licence_files"`
	TextSource   TextSource    `json:"text_source"`
	BaseModels   []BaseLicence `json:"base_models,omitempty"`
	Narrowing    []Narrowing   `json:"narrowing,omitempty"`
	Gated        string        `json:"gated,omitempty"`
	CardReadable bool          `json:"card_readable"`
	Problems     []string      `json:"problems,omitempty"`
}

// Family is a licence family reviewed once and applied as a template (ADR-152 §5). Until R4's
// migration 0115 serves templates, DefaultFamilies stands in; Approved records whether the
// one-time review has happened (none has on 2026-12-17).
type Family struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Class       string   `json:"class"`
	Names       []string `json:"names"`        // declared licence ids that belong to it
	URLPrefixes []string `json:"url_prefixes"` // official licence pages
	Marker      string   `json:"marker"`       // a title the official text carries
	Approved    bool     `json:"approved"`
}

// DefaultFamilies are the families ADR-152 §5 names, none yet approved. Their ids follow R4's
// catalog_licence_families (0115); the catalog's own list decides which exist and which are
// approved, these add the marker text and official URLs the evidence collector matches.
func DefaultFamilies() []Family {
	return []Family{
		{ID: "nvidia-open-model-license", Name: "NVIDIA Open Model License", Class: ClassCommercialConditions,
			Names:       []string{"nvidia-open-model-license", "nvidia-open-model-license-agreement", "nvidia-oml"},
			URLPrefixes: []string{"https://www.nvidia.com/en-us/agreements/enterprise-software/nvidia-open-model-license"},
			Marker:      "NVIDIA Open Model License"},
		{ID: "cc-by-4.0", Name: "Creative Commons Attribution 4.0", Class: ClassCommercialConditions,
			Names: []string{"cc-by-4.0"}, URLPrefixes: []string{"https://creativecommons.org/licenses/by/4.0"},
			Marker: "Attribution 4.0 International"},
		{ID: "openmdw", Name: "OpenMDW", Class: ClassCommercialConditions,
			Names: []string{"openmdw", "openmdw-1.0", "openmdw-1.1"}, Marker: "OpenMDW"},
		{ID: "lfm-open", Name: "LFM Open License", Class: ClassCommercialConditions,
			Names: []string{"lfm1.0", "lfm-open-license", "lfm-open-license-v1.0"}, Marker: "LFM Open License"},
		{ID: "llama-community", Name: "Llama community licences", Class: ClassCommercialConditions,
			Names: []string{"llama2", "llama3", "llama3.1", "llama3.2", "llama3.3", "llama4"}, Marker: "Llama"},
	}
}

func matchFamily(families []Family, declared, link string) *Family {
	for i := range families {
		f := &families[i]
		if slices.Contains(f.Names, declared) {
			return f
		}
		for _, p := range f.URLPrefixes {
			if link != "" && strings.HasPrefix(link, p) {
				return f
			}
		}
	}
	return nil
}

// CollectEvidence gathers the licence evidence for a release (ADR-152 §5): the card's tag, the
// licence text from the first official source available (the Hub LICENSE file, the card's
// licence link, the lab's GitHub repo found from the card, pinned at a commit), each base
// model's declared licence and any narrowing wording on the card. Sources that cannot be read
// are recorded as problems rather than failing the intake.
func CollectEvidence(ctx context.Context, c Clients, in Intake) (Evidence, error) {
	cd := in.Info.CardData
	declared, tag := declaredLicence(cd)
	ev := Evidence{
		CollectedAt: c.now(), Repo: in.Info.ID, Revision: in.Info.SHA, DeclaredTag: tag,
		DeclaredName: cd.LicenseName, DeclaredLink: cd.LicenseLink, Declared: declared,
		HFFiles: in.Observation.LicenceFiles, Gated: string(in.Info.Gated), CardReadable: in.Card != "",
	}
	if ev.HFFiles == nil {
		ev.HFFiles = []string{}
	}
	if in.CardErr != "" {
		ev.Problems = append(ev.Problems, "model card not read: "+in.CardErr)
	}
	ts, problems, err := findTextSource(ctx, c, in, DefaultFamilies())
	if err != nil {
		return Evidence{}, err
	}
	ev.TextSource, ev.Problems = ts, append(ev.Problems, problems...)
	for _, b := range in.Observation.BaseModels[:min(len(in.Observation.BaseModels), 3)] {
		ev.BaseModels = append(ev.BaseModels, baseLicence(ctx, c, b))
	}
	ev.Narrowing = FindNarrowing(in.Card, "model card")
	return ev, nil
}

func findTextSource(ctx context.Context, c Clients, in Intake, families []Family) (TextSource, []string, error) {
	var problems []string
	// 1. The Hub repo's own LICENSE file, pinned at the release commit.
	for _, f := range in.Observation.LicenceFiles {
		text, err := c.HF.File(ctx, in.Info.ID, in.Info.SHA, f)
		if err != nil {
			if ctx.Err() != nil {
				return TextSource{}, nil, err
			}
			problems = append(problems, fmt.Sprintf("hub %s not readable: %v", f, err))
			continue
		}
		return TextSource{Kind: SourceHFFile, URL: c.HF.RawURL(in.Info.ID, in.Info.SHA, f), PinnedRef: in.Info.SHA,
			Path: f, SPDX: DetectSPDX(text), SHA256: sha256Hex([]byte(text)), Bytes: len(text),
			Markers: markers(text, families), FoundBy: "hub repo file"}, problems, nil
	}
	// 2. The card's license_link: a GitHub file or a lab page.
	if link := strings.TrimSpace(in.Info.CardData.LicenseLink); strings.HasPrefix(link, "https://") {
		if repo, ref := githubRepoFromURL(link); repo != "" {
			ts, err := githubSource(ctx, c, repo, ref, "card license_link")
			if err == nil {
				return ts, problems, nil
			}
			problems = append(problems, err.Error())
		} else {
			page, err := c.Pages.Fetch(ctx, link)
			if err == nil {
				return TextSource{Kind: SourceLabPage, URL: page.URL, SHA256: page.SHA256, Bytes: page.Bytes,
					SPDX: DetectSPDX(page.Text), Markers: markers(page.Text, families), FoundBy: "card license_link"}, problems, nil
			}
			if ctx.Err() != nil {
				return TextSource{}, nil, err
			}
			problems = append(problems, err.Error())
		}
	}
	// 3. The lab's GitHub repo, found from the card text.
	if repo, ref := LabGitHubRepo(in.Card, in.Info.ID, in.Info.Author); repo != "" {
		ts, err := githubSource(ctx, c, repo, ref, "card text link")
		if err == nil {
			return ts, problems, nil
		}
		if ctx.Err() != nil {
			return TextSource{}, nil, err
		}
		problems = append(problems, err.Error())
	}
	return TextSource{}, append(problems, "no licence text found from an official source"), nil
}

func githubSource(ctx context.Context, c Clients, repo, ref, foundBy string) (TextSource, error) {
	if ref == "" {
		ref = "HEAD"
	}
	sha, err := c.GitHub.Commit(ctx, repo, ref)
	if err != nil {
		return TextSource{}, err
	}
	l, err := c.GitHub.Licence(ctx, repo, sha)
	if err != nil {
		return TextSource{}, err
	}
	return TextSource{Kind: SourceGitHub, URL: "https://github.com/" + repo + "/blob/" + sha + "/" + l.Path,
		PinnedRef: sha, Path: l.Path, SPDX: l.SPDX, SHA256: l.SHA256, Bytes: len(l.Text),
		Markers: markers(l.Text, DefaultFamilies()), FoundBy: foundBy + " (github.com/" + repo + ")"}, nil
}

func markers(text string, families []Family) []string {
	var out []string
	for _, f := range families {
		if f.Marker != "" && strings.Contains(text, f.Marker) && !slices.Contains(out, f.Marker) {
			out = append(out, f.Marker)
		}
	}
	return out
}

func baseLicence(ctx context.Context, c Clients, repo string) BaseLicence {
	info, err := c.HF.Model(ctx, repo)
	if err != nil {
		return BaseLicence{Repo: repo, Problem: err.Error()}
	}
	d, _ := declaredLicence(info.CardData)
	return BaseLicence{Repo: repo, Revision: info.SHA, Declared: d}
}

var (
	githubLinkRE = regexp.MustCompile(`https?://github\.com/([A-Za-z0-9][A-Za-z0-9_.-]*)/([A-Za-z0-9_.-]+)(?:/blob/([A-Za-z0-9_.-]+)/(LICEN[CS]E[A-Za-z0-9_.-]*))?`)
	// Tooling repos a card links to that are never the lab's own.
	genericGitHubOwners = []string{"huggingface", "vllm-project", "pytorch", "dao-ailab", "microsoft", "google", "openai", "nvidia-merlin"}
	genericGitHubNames  = []string{"vllm", "transformers", "flash-attention", "accelerate", "diffusers", "llama.cpp", "sglang"}
)

func githubRepoFromURL(raw string) (repo, ref string) {
	m := githubLinkRE.FindStringSubmatch(raw)
	if m == nil || !strings.HasPrefix(raw, "https://github.com/") {
		return "", ""
	}
	return m[1] + "/" + strings.TrimSuffix(m[2], ".git"), m[3]
}

// LabGitHubRepo picks the lab's own GitHub repo from links in the card: an explicit link to a
// LICENSE file wins, then a repo whose owner is the Hub author or whose name the model name
// starts with. Tooling repos are skipped, and mention counts only break ties. It returns "" when
// no link qualifies, and the ref of an explicit LICENSE link.
func LabGitHubRepo(card, modelID, author string) (repo, ref string) {
	if card == "" {
		return "", ""
	}
	type cand struct {
		score    int
		ref      string
		mentions int
	}
	cands := map[string]*cand{}
	var order []string
	model := strings.ToLower(modelID[strings.Index(modelID, "/")+1:])
	author = squash(author)
	for _, m := range githubLinkRE.FindAllStringSubmatch(card, -1) {
		owner, name := m[1], strings.TrimSuffix(m[2], ".git")
		if slices.Contains(genericGitHubOwners, strings.ToLower(owner)) || slices.Contains(genericGitHubNames, strings.ToLower(name)) {
			continue
		}
		key := owner + "/" + name
		c, ok := cands[strings.ToLower(key)]
		if !ok {
			c = &cand{}
			cands[strings.ToLower(key)] = c
			order = append(order, key)
		}
		c.mentions++
		if m[4] != "" && c.score < 100 {
			c.score, c.ref = 100, m[3]
		}
		if author != "" && squash(owner) == author && c.score < 50 {
			c.score = 50
		}
		if n := strings.ToLower(name); len(n) >= 3 && strings.HasPrefix(model, n) && c.score < 20 {
			c.score = 20
		}
	}
	best, bestScore := "", 0
	for _, k := range order {
		c := cands[strings.ToLower(k)]
		s := c.score*1000 + c.mentions
		if c.score > 0 && s > bestScore {
			best, bestScore = k, s
		}
	}
	if best == "" {
		return "", ""
	}
	return best, cands[strings.ToLower(best)].ref
}

func squash(s string) string {
	return strings.NewReplacer("-", "", "_", "", ".", "").Replace(strings.ToLower(s))
}

var narrowingRE = regexp.MustCompile(`(?i)\b(released for research|for research (?:purposes )?only|research purposes only|research[- ]only|non[- ]?commercial|not for commercial use|academic use only|evaluation purposes only|cc-by-nc[a-z0-9.-]*)\b`)

// FindNarrowing returns card wording that narrows the licence, each with a one-line excerpt.
func FindNarrowing(text, where string) []Narrowing {
	var out []Narrowing
	for _, loc := range narrowingRE.FindAllStringIndex(text, 20) {
		from, to := max(0, loc[0]-60), min(len(text), loc[1]+40)
		for from > 0 && from < len(text) && text[from]&0xC0 == 0x80 {
			from--
		}
		for to < len(text) && text[to]&0xC0 == 0x80 {
			to++
		}
		phrase := strings.ToLower(spaceRE.ReplaceAllString(text[loc[0]:loc[1]], " "))
		out = append(out, Narrowing{Phrase: phrase, Excerpt: strings.TrimSpace(spaceRE.ReplaceAllString(text[from:to], " ")), Where: where})
	}
	return out
}

// Proposal is the class the intake proposes for an operator to confirm (ADR-152 §5).
type Proposal struct {
	Class          string   `json:"proposed_class"`
	Family         string   `json:"family,omitempty"`
	Families       []string `json:"families,omitempty"`
	Reasons        []string `json:"reasons"`
	Conflicts      []string `json:"conflicts,omitempty"`
	Evidence       Evidence `json:"evidence"`
	EvidenceSHA256 string   `json:"evidence_sha256"`
}

// Propose decides the class from the evidence. Any conflict (sources disagree, narrowing card
// wording, a base model that is not clearly licensed, a gated or unread card for a claimed
// permissive licence) proposes needs_review, unless the evidence already says non_commercial.
func Propose(ev Evidence, families []Family) Proposal {
	p := Proposal{Evidence: ev, EvidenceSHA256: evidenceHash(ev)}
	own, fam := ownClass(&p, ev, families)
	class := own
	if fam != nil {
		p.Family, p.Families = fam.ID, []string{fam.ID}
	}
	for _, b := range ev.BaseModels {
		class = baseClass(&p, b, families, class)
	}
	for _, n := range ev.Narrowing {
		p.Conflicts = append(p.Conflicts, fmt.Sprintf("%s says %q: %q", n.Where, n.Phrase, n.Excerpt))
	}
	if ev.Gated != "" {
		if class == ClassCommercial {
			p.Conflicts = append(p.Conflicts, "the Hub repo is gated ("+ev.Gated+"): its click-through terms are not in the evidence")
		} else {
			p.Reasons = append(p.Reasons, "the Hub repo is gated ("+ev.Gated+"); its terms are the licence above")
		}
	}
	if !ev.CardReadable && class == ClassCommercial {
		p.Conflicts = append(p.Conflicts, "the model card was not read, so narrowing wording was not checked")
	}
	switch {
	case own == ClassNonCommercial:
		p.Class = ClassNonCommercial
	case len(p.Conflicts) > 0:
		p.Class = ClassNeedsReview
	default:
		p.Class = class
	}
	return p
}

func ownClass(p *Proposal, ev Evidence, families []Family) (string, *Family) {
	d, ts := ev.Declared, ev.TextSource
	switch {
	case nonCommercialID(d):
		p.Reasons = append(p.Reasons, fmt.Sprintf("declared licence %s is non-commercial", d))
		return ClassNonCommercial, nil
	case slices.Contains(permissive, d):
		if ts.URL == "" {
			p.Conflicts = append(p.Conflicts, "declared "+d+" but no licence text was found at an official source")
			return ClassCommercial, nil
		}
		if ts.SPDX != d {
			p.Conflicts = append(p.Conflicts, fmt.Sprintf("declared %s but the text at %s reads as %q", d, ts.URL, ts.SPDX))
			return ClassCommercial, nil
		}
		p.Reasons = append(p.Reasons, fmt.Sprintf("declared %s (card tag %q); the %s text at %s is %s (sha256 %s)",
			d, ev.DeclaredTag, ts.FoundBy, ts.URL, ts.SPDX, ts.SHA256[:12]))
		return ClassCommercial, nil
	}
	fam := matchFamily(families, d, ev.DeclaredLink)
	if fam == nil {
		p.Conflicts = append(p.Conflicts, fmt.Sprintf("declared licence %q is neither permissive nor a known family", d))
		return ClassNeedsReview, nil
	}
	if ts.URL == "" || !slices.Contains(ts.Markers, fam.Marker) {
		p.Conflicts = append(p.Conflicts, fmt.Sprintf("declared %s (family %s) but no official text carrying %q was found", d, fam.ID, fam.Marker))
		return fam.Class, fam
	}
	state := "pending its one-time family review"
	if fam.Approved {
		state = "family template approved"
	}
	p.Reasons = append(p.Reasons, fmt.Sprintf("declared %s matches family %s (%s); text from %s at %s (sha256 %s)",
		d, fam.ID, state, ts.FoundBy, ts.URL, ts.SHA256[:12]))
	return fam.Class, fam
}

func baseClass(p *Proposal, b BaseLicence, families []Family, class string) string {
	switch {
	case b.Problem != "":
		p.Conflicts = append(p.Conflicts, fmt.Sprintf("base model %s licence not read: %s", b.Repo, b.Problem))
	case nonCommercialID(b.Declared):
		p.Conflicts = append(p.Conflicts, fmt.Sprintf("base model %s is %s (non-commercial)", b.Repo, b.Declared))
	case slices.Contains(permissive, b.Declared):
		p.Reasons = append(p.Reasons, fmt.Sprintf("base model %s@%s declares %s", b.Repo, short(b.Revision), b.Declared))
	default:
		f := matchFamily(families, b.Declared, "")
		if f == nil {
			p.Conflicts = append(p.Conflicts, fmt.Sprintf("base model %s declares %q, not a known class", b.Repo, b.Declared))
			return class
		}
		if !slices.Contains(p.Families, f.ID) {
			p.Families = append(p.Families, f.ID)
		}
		if p.Family == "" {
			p.Family = f.ID
		}
		p.Reasons = append(p.Reasons, fmt.Sprintf("base model %s@%s declares %s: family %s's conditions also apply",
			b.Repo, short(b.Revision), b.Declared, f.ID))
		return stricter(class, f.Class)
	}
	return class
}

func short(sha string) string { return sha[:min(len(sha), 12)] }

// evidenceHash identifies what the decision rests on, so re-running intake on unchanged
// licence terms proposes nothing new. It leaves out what moves without the terms moving: the
// collection time, the repo's and base models' current commits, the commit a licence text was
// pinned at (its SHA-256 stays in), and transient problems such as a refused read.
func evidenceHash(ev Evidence) string {
	ev.CollectedAt, ev.Revision, ev.Problems = time.Time{}, "", nil
	ev.TextSource.PinnedRef, ev.TextSource.URL = "", ""
	ev.BaseModels = slices.Clone(ev.BaseModels)
	for i := range ev.BaseModels {
		ev.BaseModels[i].Revision, ev.BaseModels[i].Problem = "", ""
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return ""
	}
	return sha256Hex(b)
}
