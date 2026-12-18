package modelintake

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Draft wrappers (Plan 39 R6): files an agent or operator reviews and finishes before
// packaging a release on a stock engine with R2's realtime adapter. Nothing here builds,
// pushes or deploys.

//go:embed drafts/*
var draftFS embed.FS

// AdapterProtocol is the realtime adapter protocol version drafts declare (ADR-151 §5.3).
const AdapterProtocol = "2026-12-17"

// PlaceholderSHA256 marks a small non-LFS file whose SHA-256 the Hub tree does not give; the
// packager pins it (the Hub's LFS ids are the weights' SHA-256, so weights are always pinned).
const PlaceholderSHA256 = "sha256:PIN_AT_PACKAGING"

// draftGPUType is the GPU the drafts size against (H100 80 GB, the pilot hardware).
const (
	draftGPUType  = "H100"
	draftGPUBytes = 80e9
	// memoryHeadroom covers KV caches, activations and the CUDA context over the BF16 weights.
	memoryHeadroom = 1.3
)

type engineProfile struct {
	Match         string   `json:"match"`
	Engine        string   `json:"engine"`
	Version       string   `json:"version"`
	Image         string   `json:"image"`
	AdapterEngine string   `json:"adapter_engine"`
	Mode          string   `json:"mode"`
	GPUs          int      `json:"gpus"`
	ServeArgs     []string `json:"serve_args"`
	Plugin        string   `json:"plugin"`
	Notes         []string `json:"notes"`
}

type engineTable struct {
	Profiles []engineProfile `json:"profiles"`
	Fallback engineProfile   `json:"fallback"`
}

func loadEngines() (engineTable, error) {
	raw, err := draftFS.ReadFile("drafts/engines.json")
	if err != nil {
		return engineTable{}, fmt.Errorf("engine table: %w", err)
	}
	var t engineTable
	if err := json.Unmarshal(raw, &t); err != nil {
		return engineTable{}, fmt.Errorf("engine table: %w", err)
	}
	return t, nil
}

func (t engineTable) profile(repo string) engineProfile {
	for _, p := range t.Profiles {
		if ok, _ := path.Match(p.Match, repo); ok {
			return p
		}
	}
	return t.Fallback
}

// FileDrafter writes one draft directory per release revision under Dir.
type FileDrafter struct {
	Dir           string
	AdapterCommit string // semafore-engines commit whose engines/realtime the image installs
	Now           func() time.Time
}

var (
	nonSlug        = regexp.MustCompile(`[^a-z0-9]+`)
	nonModelName   = regexp.MustCompile(`[^a-z0-9.]+`)
	artifactPathRE = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,240}$`)
	hex64          = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// CatalogModelID maps a Hub repo to a catalog owner/name (ADR-152 §3 id rules).
func CatalogModelID(repo string) string {
	owner, name, _ := strings.Cut(strings.ToLower(repo), "/")
	owner = strings.Trim(nonSlug.ReplaceAllString(owner, "-"), "-")
	name = strings.Trim(nonModelName.ReplaceAllString(name, "-"), "-.")
	return trimTo(owner, 39) + "/" + trimTo(name, 64)
}

// CatalogAppName is the Semafore-org app name of a dated catalog revision.
func CatalogAppName(repo, date string) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(repo), "-"), "-")
	return "catalog-" + strings.Trim(trimTo(slug, 63-len("catalog-")-len(date)-1), "-") + "-" + date
}

func trimTo(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

type draftData struct {
	Repo, Revision, ReleaseID, ReleaseClass, ModelID, AppName, Date, AdapterCommit string
	Profile                                                                        engineProfile
	AdapterEngine                                                                  string
	GPUs                                                                           int
	GPUType                                                                        string
	WeightGB, NeedGB                                                               string
	Proposal                                                                       Proposal
	Observation                                                                    Observation
	Files, Pinned, Unpinned                                                        int
	ServeArgs, PluginLine                                                          string
	Skipped                                                                        []string
}

// Draft writes the draft wrapper for a release into Dir/<owner>-<name>/<revision[:12]>/ and
// returns that directory. An existing draft directory is left untouched: drafts are reviewed
// and edited by hand.
func (d *FileDrafter) Draft(_ context.Context, in Intake, rel StoredRelease, p Proposal) (string, error) {
	if d.Dir == "" || !shaRE.MatchString(d.AdapterCommit) {
		return "", errors.New("draft: a directory and the adapter's full commit are required")
	}
	now := time.Now().UTC()
	if d.Now != nil {
		now = d.Now().UTC()
	}
	dir := filepath.Join(d.Dir, strings.ReplaceAll(CatalogModelID(in.Info.ID), "/", "-"), in.Info.SHA[:12])
	if _, err := os.Stat(dir); err == nil {
		return dir, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("draft %s: %w", dir, err)
	}
	engines, err := loadEngines()
	if err != nil {
		return "", err
	}
	data := d.data(in, rel, p, engines.profile(in.Info.ID), now)
	files, err := d.render(in, data)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", fmt.Errorf("draft %s: %w", dir, err)
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".draft-")
	if err != nil {
		return "", fmt.Errorf("draft %s: %w", dir, err)
	}
	for name, body := range files {
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(filepath.Join(tmp, name), body, mode); err != nil {
			_ = os.RemoveAll(tmp)
			return "", fmt.Errorf("draft %s: %w", name, err)
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		_ = os.RemoveAll(tmp)
		if _, statErr := os.Stat(dir); statErr == nil {
			return dir, nil // another run wrote it first
		}
		return "", fmt.Errorf("draft %s: %w", dir, err)
	}
	return dir, nil
}

func (d *FileDrafter) data(in Intake, rel StoredRelease, p Proposal, prof engineProfile, now time.Time) draftData {
	date := now.Format("20060102")
	var weights int64
	for _, e := range in.Tree {
		if e.Type == "file" && slices.Contains(weightExt, strings.ToLower(path.Ext(e.Path))) {
			weights += e.Size
		}
	}
	need := float64(weights) * memoryHeadroom
	gpus := prof.GPUs
	if gpus == 0 {
		gpus = 1
		for float64(gpus)*draftGPUBytes < need && gpus < appspec.MaxGPUsPerReplica {
			gpus *= 2
		}
	}
	data := draftData{
		Repo: in.Info.ID, Revision: in.Info.SHA, ReleaseID: rel.ID, ReleaseClass: rel.LicenceClass,
		ModelID: CatalogModelID(in.Info.ID), AppName: CatalogAppName(in.Info.ID, date), Date: now.Format(time.DateOnly),
		AdapterCommit: d.AdapterCommit, Profile: prof, AdapterEngine: prof.AdapterEngine, GPUs: gpus, GPUType: draftGPUType,
		WeightGB: fmt.Sprintf("%.1f", float64(weights)/1e9), NeedGB: fmt.Sprintf("%.1f", need/1e9),
		Proposal: p, Observation: in.Observation, ServeArgs: strings.Join(prof.ServeArgs, " "),
	}
	if data.AdapterEngine == "" {
		data.AdapterEngine = "TODO-no-adapter-binding"
	}
	if prof.Plugin != "" {
		ts := p.Evidence.TextSource
		if ts.Kind == SourceGitHub {
			repo := strings.TrimPrefix(ts.URL, "https://github.com/")
			repo = repo[:strings.Index(repo, "/blob/")]
			data.PluginLine = fmt.Sprintf("git+https://github.com/%s@%s", repo, ts.PinnedRef)
		}
	}
	return data
}

var draftFuncs = template.FuncMap{
	"join": strings.Join,
	"inc":  func(i int) int { return i + 1 },
	"short": func(s string) string {
		return s[:min(len(s), 12)]
	},
}

func (d *FileDrafter) render(in Intake, data draftData) (map[string][]byte, error) {
	manifest, skipped := artifactManifest(in.Tree)
	data.Skipped = skipped
	data.Files = len(manifest.Files)
	for _, f := range manifest.Files {
		if f.SHA256 == PlaceholderSHA256 {
			data.Unpinned++
		}
	}
	data.Pinned = data.Files - data.Unpinned
	spec := draftSpec(data, manifest)
	appJSON, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("draft app.json: %w", err)
	}
	source := map[string]any{"huggingface": map[string]string{"repository": in.Info.ID, "revision": in.Info.SHA}}
	sourceJSON, err := json.MarshalIndent(source, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("draft artifact-source.json: %w", err)
	}
	releaseJSON, err := json.MarshalIndent(map[string]any{
		"release_id": data.ReleaseID, "release": in.Release, "observation": in.Observation, "licence_proposal": data.Proposal,
		"catalog_model_id": data.ModelID, "app": data.AppName, "engine": data.Profile,
	}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("draft release.json: %w", err)
	}
	out := map[string][]byte{
		"app.json": append(appJSON, '\n'), "artifact-source.json": append(sourceJSON, '\n'), "release.json": append(releaseJSON, '\n'),
	}
	for _, name := range []string{"Dockerfile", "conformance.sh", "REVIEW.md"} {
		tmpl, err := template.New(name+".tmpl").Funcs(draftFuncs).ParseFS(draftFS, "drafts/"+name+".tmpl")
		if err != nil {
			return nil, fmt.Errorf("draft template %s: %w", name, err)
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, data); err != nil {
			return nil, fmt.Errorf("draft %s: %w", name, err)
		}
		out[name] = buf.Bytes()
	}
	return out, nil
}

// artifactManifest pins every file the engine needs at the release commit: LFS files by their
// SHA-256 (the Hub's LFS id), small files with a placeholder. Docs and images are skipped.
func artifactManifest(tree []TreeEntry) (appspec.ArtifactManifest, []string) {
	m := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot + "/model"}
	var skipped []string
	var total int64
	for _, e := range tree {
		if e.Type != "file" {
			continue
		}
		ext := strings.ToLower(path.Ext(e.Path))
		base := path.Base(e.Path)
		if base == ".gitattributes" || strings.EqualFold(base, "README.md") ||
			slices.Contains([]string{".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp", ".mp4", ".pdf"}, ext) {
			continue
		}
		if len(m.Files) >= 256 || total+e.Size > appspec.MaxArtifactBytes || !artifactPathRE.MatchString(e.Path) {
			skipped = append(skipped, e.Path)
			continue
		}
		f := appspec.ArtifactFile{Path: e.Path, Size: e.Size, SHA256: PlaceholderSHA256}
		if e.LFS != nil && hex64.MatchString(e.LFS.OID) {
			f.SHA256 = "sha256:" + e.LFS.OID
		}
		total += e.Size
		m.Files = append(m.Files, f)
	}
	return m, skipped
}

func draftSpec(d draftData, manifest appspec.ArtifactManifest) appspec.Spec {
	sessions := 8 // placeholder until the capacity-at-SLO benchmark sets it
	return appspec.Spec{
		Name:               d.AppName,
		Image:              "semafore-catalog/" + strings.TrimPrefix(d.AppName, "catalog-") + "@sha256:PIN_AT_BUILD",
		Command:            []string{"semafore-start"},
		Port:               8000,
		Path:               "/v1/realtime",
		Protocol:           "websocket",
		Health:             appspec.Health{Path: "/health", StartupTimeoutS: int(math.Min(3600, 900+60*float64(d.GPUs)))},
		GPU:                appspec.GPU{Type: d.GPUType, Count: d.GPUs},
		SessionsPerReplica: sessions,
		Session:            appspec.Session{IdleTimeoutS: 120, MaxDurationS: 3600, RealtimeAdapter: AdapterProtocol},
		Recycle:            "reuse",
		Scaling:            appspec.Scaling{MinWarm: 0, MaxReplicas: 1},
		Env:                []string{"DO_NOT_TRACK=1", "HF_HUB_OFFLINE=1", "VLLM_NO_USAGE_STATS=1"},
		Artifacts:          &manifest,
	}
}
