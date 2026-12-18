package modelintake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// Release is a catalog release record as the operator API takes it (ADR-152 §4.1); the JSON
// names match POST /v1/operator/catalog/releases.
type Release struct {
	Source        string     `json:"source"`
	Repo          string     `json:"repo"`
	Revision      string     `json:"revision"`
	LicenceID     string     `json:"licence_id"`
	LicenceFileID string     `json:"licence_file_id"`
	LicenceURL    string     `json:"licence_url"`
	Gated         bool       `json:"gated"`
	Modality      string     `json:"modality"`
	SizeBytes     *int64     `json:"size_bytes,omitempty"`
	Parameters    *int64     `json:"parameters,omitempty"`
	Likes         *int64     `json:"likes,omitempty"`
	Downloads30d  *int64     `json:"downloads_30d,omitempty"`
	PopularityAt  *time.Time `json:"popularity_at,omitempty"`
	IntakeBy      string     `json:"intake_by"`
	Notes         string     `json:"notes"`
}

// Observation is what the watcher saw of a release at one time: the intake metadata that the
// release record has no column for, and a popularity reading (migration 0116).
type Observation struct {
	PipelineTag    string    `json:"pipeline_tag"`
	Library        string    `json:"library"`
	BaseModels     []string  `json:"base_models"`
	LicenceTag     string    `json:"licence_tag"`
	LicenceName    string    `json:"licence_name"`
	LicenceLink    string    `json:"licence_link"`
	GatedMode      string    `json:"gated_mode"`
	HasLicenceFile bool      `json:"has_licence_file"`
	LicenceFiles   []string  `json:"licence_files"`
	LastModified   time.Time `json:"last_modified"`
	WeightsDigest  string    `json:"weights_digest"`
	WeightFiles    int       `json:"weight_files"`
	CardSHA256     string    `json:"card_sha256"`
	Likes          int64     `json:"likes"`
	Downloads30d   int64     `json:"downloads_30d"`
	ObservedAt     time.Time `json:"observed_at"`
}

// Intake is one repo read at its current commit.
type Intake struct {
	Info        ModelInfo
	Tree        []TreeEntry
	Card        string // "" when unreadable
	CardErr     string
	Release     Release
	Observation Observation
}

// Watcher identity in intake_by and the audit trail.
const IntakeActor = "hf-watcher"

// Inspect reads repo's metadata, file tree and card at its current commit and builds the
// release record. It does not read any weight file. A repo whose modality is outside the
// catalog's categories is an error wrapping ErrUnsupportedModality.
func Inspect(ctx context.Context, c Clients, repo string) (Intake, error) {
	info, err := c.HF.Model(ctx, repo)
	if err != nil {
		return Intake{}, err
	}
	return InspectInfo(ctx, c, info)
}

// ErrUnsupportedModality marks a repo that no catalog category fits.
var ErrUnsupportedModality = errors.New("modelintake: modality outside the catalog's categories")

// InspectInfo is Inspect for an already-read model record.
func InspectInfo(ctx context.Context, c Clients, info ModelInfo) (Intake, error) {
	pipeline := info.PipelineTag
	if pipeline == "" {
		pipeline = info.CardData.PipelineTag
	}
	modality := Modality(pipeline, info.Tags)
	if modality == "" {
		return Intake{}, fmt.Errorf("%s (pipeline %q): %w", info.ID, pipeline, ErrUnsupportedModality)
	}
	tree, err := c.HF.Tree(ctx, info.ID, info.SHA)
	if err != nil {
		return Intake{}, err
	}
	in := Intake{Info: info, Tree: tree}
	card, err := c.HF.Card(ctx, info.ID, info.SHA)
	switch {
	case err == nil:
		in.Card = card
	case errors.Is(err, ErrGated):
		in.CardErr = "gated: the Hub does not serve the card without accepting the repo's terms"
	case errors.Is(err, ErrNotFound):
		in.CardErr = "the repo has no README.md"
	default:
		return Intake{}, err
	}
	now := c.now()
	declared, tag := declaredLicence(info.CardData)
	var size int64
	for _, e := range tree {
		if e.Type == "file" {
			size += e.Size
		}
	}
	digest, weights := weightsDigest(tree)
	in.Observation = Observation{
		PipelineTag: pipeline, Library: info.LibraryName, BaseModels: baseModels(info.CardData.BaseModel),
		LicenceTag: tag, LicenceName: info.CardData.LicenseName, LicenceLink: info.CardData.LicenseLink,
		GatedMode: string(info.Gated), LicenceFiles: licenceFiles(tree), LastModified: info.LastModified,
		WeightsDigest: digest, WeightFiles: weights, Likes: info.Likes, Downloads30d: info.Downloads, ObservedAt: now,
	}
	in.Observation.HasLicenceFile = len(in.Observation.LicenceFiles) > 0
	if in.Card != "" {
		sum := sha256.Sum256([]byte(in.Card))
		in.Observation.CardSHA256 = hex.EncodeToString(sum[:])
	}
	likes, downloads := info.Likes, info.Downloads
	in.Release = Release{
		Source: "huggingface", Repo: info.ID, Revision: info.SHA, LicenceID: declared,
		Gated: info.Gated != "", Modality: modality, SizeBytes: &size, Likes: &likes, Downloads30d: &downloads,
		PopularityAt: &now, IntakeBy: IntakeActor, Notes: intakeNotes(pipeline, tag, info.CardData.LicenseName, in.CardErr),
	}
	if info.Safetensors != nil && info.Safetensors.Total > 0 {
		p := info.Safetensors.Total
		in.Release.Parameters = &p
	}
	return in, nil
}

// Modality maps a Hub pipeline tag (and, for any-to-any, the repo's tags) to a catalog category,
// or "" when none fits.
func Modality(pipelineTag string, tags []string) string {
	switch pipelineTag {
	case "audio-to-audio":
		return "speech_to_speech"
	case "text-to-speech", "text-to-audio":
		return "speech"
	case "automatic-speech-recognition":
		return "speech_recognition"
	case "any-to-any":
		if hasAny(tags, "text-to-audio", "audio-to-audio", "speech-to-speech", "full-duplex", "speech", "audio", "voice") {
			return "speech_to_speech"
		}
	}
	if hasAny(tags, "world-model", "world-models", "interactive-video") {
		return "world_model"
	}
	return ""
}

func hasAny(tags []string, want ...string) bool {
	for _, t := range tags {
		if slices.Contains(want, strings.ToLower(t)) {
			return true
		}
	}
	return false
}

// declaredLicence is the licence id the card declares, and the raw tag. A tag of "other" with
// a license_name (as Qwen3-Omni has, "apache-2.0") declares that name.
func declaredLicence(cd CardData) (declared, tag string) {
	if len(cd.License) > 0 {
		tag = normLicence(cd.License[0])
	}
	declared = tag
	if (tag == "other" || tag == "") && strings.TrimSpace(cd.LicenseName) != "" {
		declared = normLicence(cd.LicenseName)
	}
	if declared == "" {
		declared = "unknown"
	}
	return declared, tag
}

func normLicence(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), " ", "-")
}

func baseModels(l StringList) []string {
	out := make([]string, 0, len(l))
	for _, b := range l {
		if b = strings.TrimSpace(b); ValidRepoID(b) && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}

// licenceFiles are top-level LICENSE/LICENCE/NOTICE-style files.
func licenceFiles(tree []TreeEntry) []string {
	var out []string
	for _, e := range tree {
		if e.Type != "file" || strings.Contains(e.Path, "/") {
			continue
		}
		up := strings.ToUpper(e.Path)
		if strings.HasPrefix(up, "LICENSE") || strings.HasPrefix(up, "LICENCE") || strings.HasPrefix(up, "COPYING") {
			out = append(out, e.Path)
		}
	}
	slices.Sort(out)
	return out
}

var weightExt = []string{".safetensors", ".bin", ".pt", ".pth", ".ckpt", ".gguf", ".onnx", ".nemo", ".npz", ".msgpack", ".h5"}

// weightsDigest identifies the weights: SHA-256 over the sorted weight files' paths and LFS ids.
// Two commits that only change the card have the same digest.
func weightsDigest(tree []TreeEntry) (string, int) {
	var lines []string
	for _, e := range tree {
		if e.Type != "file" || !slices.Contains(weightExt, strings.ToLower(path.Ext(e.Path))) {
			continue
		}
		oid := e.OID // a gated repo's anonymous tree masks LFS ids: path and size still count
		if e.LFS != nil && e.LFS.OID != "" {
			oid = e.LFS.OID
		}
		lines = append(lines, fmt.Sprintf("%s\x00%s\x00%d", e.Path, oid, e.Size))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:]), len(lines)
}

func intakeNotes(pipeline, tag, name, cardErr string) string {
	parts := []string{"hf intake: pipeline " + pipeline}
	if tag == "other" && name != "" {
		parts = append(parts, fmt.Sprintf("card licence tag other with license_name %q", name))
	}
	if cardErr != "" {
		parts = append(parts, "card: "+cardErr)
	}
	return strings.Join(parts, "; ")
}
