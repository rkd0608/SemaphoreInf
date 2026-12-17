package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/engines"
)

// Image CUDA preflight (ADR-145). A GPU image built for a newer CUDA major than a worker's
// driver supports exits at start-up on every worker (2026-12-16: vLLM v0.35.0, CUDA 13.2, on
// H100 workers with driver 575.57.08, CUDA 12.9). Deploy and stage refuse such an image when
// every GPU placement that could run the revision is known to be too old. A placement with no
// declared driver fact never refuses: unknown is not incompatible.

// PlacementCUDA is one GPU placement's driver fact from the provider catalog.
type PlacementCUDA struct {
	// Name is the catalog profile name.
	Name string
	// Provider is the platform's provider name, as a revision's placement lists it.
	Provider string
	GPU      appspec.GPU
	// AnyRevision marks a placement whose catalog entry does not say which provider or GPU it
	// offers, such as a host pool: it counts as able to run every GPU revision.
	AnyRevision bool
	// DriverMax is the newest CUDA the placement's driver supports; zero is unknown.
	DriverMax appspec.CUDAVersion
	// ForwardCompatibleMajor, when set, is the newest CUDA major the placement runs through
	// NVIDIA's forward-compatibility libraries. Only an operator who verified that path sets it.
	ForwardCompatibleMajor int
}

// runs reports whether the placement can run an image built for CUDA v.
func (p PlacementCUDA) runs(v appspec.CUDAVersion) bool {
	return p.DriverMax.IsZero() || v.Major <= p.DriverMax.Major || v.Major <= p.ForwardCompatibleMajor
}

// ErrImageCUDA reports an image that needs a newer CUDA than the fleet's drivers support.
var ErrImageCUDA = errors.New("image needs a newer CUDA than the GPU workers support")

// ImageCUDAError names the image's CUDA, the placements that could run the revision and what
// to use instead.
type ImageCUDAError struct {
	Image      appspec.ImageCUDA `json:"image"`
	Placements []PlacementCUDA   `json:"-"`
}

func (e *ImageCUDAError) Is(target error) bool { return target == ErrImageCUDA }

func (e *ImageCUDAError) Error() string {
	var b strings.Builder
	image := "the image"
	if e.Image.Tag != "" {
		image = e.Image.Tag
	}
	fmt.Fprintf(&b, "%s is built for CUDA %s (%s in its image config), but every GPU worker that could run this revision supports at most CUDA %d (",
		image, e.Image.Version, e.Image.Source, e.fleetMajor())
	for i, p := range e.Placements {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s: driver supports CUDA %s", p.Name, p.DriverMax)
	}
	fmt.Fprintf(&b, "), so the app would exit at start-up on every worker. Use an image built for CUDA %d", e.fleetMajor())
	if suggestion := e.suggestion(); suggestion != "" {
		b.WriteString(": " + suggestion)
	}
	b.WriteString(".")
	return b.String()
}

// fleetMajor is the newest CUDA major any candidate placement runs.
func (e *ImageCUDAError) fleetMajor() int {
	best := 0
	for _, p := range e.Placements {
		best = max(best, p.DriverMax.Major, p.ForwardCompatibleMajor)
	}
	return best
}

// suggestion names a matching build when the image is a known one.
func (e *ImageCUDAError) suggestion() string {
	tag := e.Image.Tag
	if !strings.Contains(tag, "vllm") {
		return ""
	}
	if catalog, err := engines.Load(); err == nil {
		types := make([]string, 0, len(e.Placements))
		for _, p := range e.Placements {
			if p.GPU.Type != "" {
				types = append(types, p.GPU.Type)
			}
		}
		if engine := catalog.Suggest(tag, e.fleetMajor(), types); engine != "" {
			return engine
		}
	}
	repo, version, _ := strings.Cut(tag, ":")
	if i := strings.LastIndex(version, "-cu"); i > 0 {
		version = version[:i]
	}
	if e.fleetMajor() == 12 {
		return fmt.Sprintf("vLLM publishes CUDA 12.9 builds with a -cu129 tag suffix, such as %s:%s-cu129 (check that the tag exists)", repo, version)
	}
	return "a vLLM build whose tag names that CUDA version"
}

// RequiredImageCUDA is the CUDA a GPU revision's image needs from the worker's driver: zero
// for a CPU revision, an image that names no CUDA, an unreadable version, or an image whose
// forward-compatibility libraries are turned on (by the image or the app's env).
func RequiredImageCUDA(spec appspec.Spec, proof *appspec.ImageProof) (appspec.ImageCUDA, bool) {
	if proof == nil || spec.GPU.Count == 0 {
		return appspec.ImageCUDA{}, false
	}
	image, err := proof.CUDA()
	if err != nil || image == nil {
		return appspec.ImageCUDA{}, false // an unreadable version is unknown, not incompatible
	}
	compat := image.ForwardCompatible
	for _, e := range spec.Env { // the app's env overrides the image's
		if k, v, ok := strings.Cut(e, "="); ok && k == appspec.ForwardCompatibilityEnv {
			compat = appspec.EnvEnabled(v)
		}
	}
	if compat {
		return appspec.ImageCUDA{}, false // the image brings its own libraries; ADR-144 catches a failure
	}
	return *image, true
}

// CheckImageCUDA refuses a GPU revision whose image needs a newer CUDA major than every
// placement that could run it supports. CPU revisions, images that name no CUDA, revisions no
// placement could run and placements without a driver fact are left alone.
func CheckImageCUDA(spec appspec.Spec, proof *appspec.ImageProof, fleet []PlacementCUDA) error {
	image, needed := RequiredImageCUDA(spec, proof)
	if !needed || len(fleet) == 0 {
		return nil
	}
	var candidates []PlacementCUDA
	for _, p := range fleet {
		if !p.AnyRevision && (!spec.AllowsProvider(p.Provider) || !spec.AllowsGPU(p.GPU)) {
			continue
		}
		if p.runs(image.Version) {
			return nil
		}
		candidates = append(candidates, p)
	}
	if len(candidates) == 0 {
		return nil // no placement could run it; scheduling reports that on its own
	}
	return &ImageCUDAError{Image: image, Placements: candidates}
}

// SetPlacementCUDA records the GPU placements' driver facts for the deploy preflight.
func (s *Store) SetPlacementCUDA(fleet []PlacementCUDA) error {
	for _, p := range fleet {
		if p.Name == "" || p.Provider == "" || p.ForwardCompatibleMajor < 0 ||
			(p.ForwardCompatibleMajor > 0 && p.DriverMax.IsZero()) {
			return fmt.Errorf("appdir: invalid placement CUDA fact %+v", p)
		}
	}
	declared := false
	for _, p := range fleet {
		declared = declared || !p.DriverMax.IsZero()
	}
	if !declared {
		fleet = nil // no fact anywhere: the preflight stays off
	}
	s.placementCUDA = append([]PlacementCUDA(nil), fleet...)
	return nil
}

// PlacementCUDAView is a placement's driver fact as the capabilities endpoint reports it, so
// the CLI can warn before an upload that the server would refuse (ADR-149).
type PlacementCUDAView struct {
	Name                   string `json:"name"`
	Provider               string `json:"provider,omitempty"`
	GPUType                string `json:"gpu_type,omitempty"`
	GPUCount               int    `json:"gpu_count,omitempty"`
	AnyRevision            bool   `json:"any_revision,omitempty"`
	DriverMax              string `json:"driver_max,omitempty"`
	ForwardCompatibleMajor int    `json:"forward_compatible_major,omitempty"`
}

// PlacementCUDAFacts lists the driver facts the deploy preflight uses; empty while none is
// declared, when the preflight is off.
func (s *Store) PlacementCUDAFacts() []PlacementCUDAView {
	out := make([]PlacementCUDAView, 0, len(s.placementCUDA))
	for _, p := range s.placementCUDA {
		view := PlacementCUDAView{Name: p.Name, Provider: p.Provider, GPUType: p.GPU.Type, GPUCount: p.GPU.Count,
			AnyRevision: p.AnyRevision, ForwardCompatibleMajor: p.ForwardCompatibleMajor}
		if !p.DriverMax.IsZero() {
			view.DriverMax = p.DriverMax.String()
		}
		out = append(out, view)
	}
	return out
}

// PlacementCUDAFromView reads a reported fact back; it refuses a malformed driver version.
func PlacementCUDAFromView(v PlacementCUDAView) (PlacementCUDA, error) {
	p := PlacementCUDA{Name: v.Name, Provider: v.Provider, GPU: appspec.GPU{Type: v.GPUType, Count: v.GPUCount},
		AnyRevision: v.AnyRevision, ForwardCompatibleMajor: v.ForwardCompatibleMajor}
	if v.DriverMax != "" {
		max, err := appspec.ParseCUDAVersion(v.DriverMax)
		if err != nil {
			return PlacementCUDA{}, fmt.Errorf("placement %s: %w", v.Name, err)
		}
		p.DriverMax = max
	}
	if p.ForwardCompatibleMajor < 0 {
		return PlacementCUDA{}, fmt.Errorf("placement %s: invalid forward-compatible major", v.Name)
	}
	return p, nil
}

// checkImageCUDA runs the preflight on an organization spec and its proof and returns the
// CUDA version the revision records for placement (ADR-148), empty when none is needed. The
// need is recorded even while no placement declares a driver fact, so routing holds as soon as
// one does.
func (s *Store) checkImageCUDA(app string, spec json.RawMessage, proof *appspec.ImageProof) (string, error) {
	if proof == nil {
		return "", nil
	}
	parsed, err := ParseOrgSpec(app, spec)
	if err != nil {
		return "", nil // resolveOrgImage already refused an unparsable spec
	}
	if err := CheckImageCUDA(parsed, proof, s.placementCUDA); err != nil {
		return "", err
	}
	if image, needed := RequiredImageCUDA(parsed, proof); needed {
		return image.Version.String(), nil
	}
	return "", nil
}

// PlacementDriver is one placement's declared driver fact, as the controller's allocator holds
// it to route revisions (ADR-148). The zero value is unknown and routes everything.
type PlacementDriver struct {
	DriverMax              appspec.CUDAVersion
	ForwardCompatibleMajor int
}

// Runs reports whether the placement's workers run an image built for CUDA need.
func (d PlacementDriver) Runs(need appspec.CUDAVersion) bool {
	return PlacementCUDA{DriverMax: d.DriverMax, ForwardCompatibleMajor: d.ForwardCompatibleMajor}.runs(need)
}

// checkRevisionDriver refuses a placement whose declared driver cannot run the revision's
// recorded image CUDA, so a mixed fleet or a driver rollback never starts a worker that would
// exit at start-up. Revisions without a recorded need, and placements without a fact, pass.
func checkRevisionDriver(ctx context.Context, tx pgx.Tx, revision string, driver PlacementDriver) error {
	if driver.DriverMax.IsZero() || revision == "" {
		return nil
	}
	var need string
	err := tx.QueryRow(ctx, `SELECT COALESCE(to_jsonb(v)->>'image_cuda','') FROM app_org_revisions v WHERE revision_id=$1`, revision).Scan(&need)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // not an organization revision: nothing recorded
	}
	if err != nil {
		return fmt.Errorf("read revision CUDA: %w", err)
	}
	if need == "" {
		return nil
	}
	v, err := appspec.ParseCUDAVersion(need)
	if err != nil || driver.Runs(v) {
		return nil
	}
	return fmt.Errorf("%w: the revision's image needs CUDA %s and this placement's driver supports CUDA %s", ErrPlacementUnavailable, v, driver.DriverMax)
}
