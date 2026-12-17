// Package engines is the Semafore engine catalog (ADR-149): serving engines a customer picks by
// name ("vllm@0.35-cu13") instead of a raw registry digest. Each entry pins an upstream digest
// whose registry documents ship in proofs/ and are verified against it, records the CUDA the
// image is built for and the GPU types it is meant for, and names the thin fix layer applied
// when the upstream image needs one. An app spec's "engine" resolves to the entry's image and
// verified image proof before upload, so the API's CUDA preflight (ADR-145) and placement
// routing (ADR-148) see the real image.
package engines

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

//go:embed catalog.json proofs/*.json
var files embed.FS

// Status says how far an entry has been proven.
const (
	// StatusProven: the image served real traffic on the platform's GPU fleet.
	StatusProven = "proven"
	// StatusPublished: the image is fixed and verified; its GPU smoke test has not run yet.
	StatusPublished = "published"
	// StatusPendingBuild: the fix layer has not been built and published yet; it cannot resolve.
	StatusPendingBuild = "pending_build"
)

// Upstream is the image an entry starts from.
type Upstream struct {
	Image string `json:"image"`
	Tag   string `json:"tag"`
	Proof string `json:"proof"`
}

// Fix is one known problem in the upstream image and what the fix layer changes.
type Fix struct {
	ID  string `json:"id"`
	Why string `json:"why"`
}

// Engine is one catalog entry.
type Engine struct {
	Ref      string   `json:"ref"`
	Engine   string   `json:"engine"`
	Version  string   `json:"version"`
	CUDA     string   `json:"cuda"`
	GPUTypes []string `json:"gpu_types"`
	Upstream Upstream `json:"upstream"`
	Fixes    []Fix    `json:"fixes"`
	// Build is the fix layer's build context (a Dockerfile FROM the upstream digest).
	Build string `json:"build,omitempty"`
	// Image is what apps run: the upstream digest when no fix is needed, else the published
	// fix layer. Empty until published.
	Image    string `json:"image"`
	Proof    string `json:"proof"`
	Status   string `json:"status"`
	Requires string `json:"requires"`
	Evidence string `json:"evidence"`
}

// Catalog is the whole embedded catalog.
type Catalog struct {
	SchemaVersion int `json:"schema_version"`
	Note          string
	SmokeModel    struct {
		Repository string `json:"repository"`
		Revision   string `json:"revision"`
	} `json:"smoke_model"`
	Engines []Engine `json:"engines"`
}

var (
	refPattern     = regexp.MustCompile(`^([a-z][a-z0-9-]{0,30})@([0-9]{1,3}\.[0-9]{1,3})-cu([0-9]{2,3})$`)
	versionPattern = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}(\.[0-9]{1,3})?$`)
	fixIDPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,40}$`)
	proofPath      = regexp.MustCompile(`^proofs/[a-z0-9._-]{1,120}\.image-proof\.json$`)
	buildPath      = regexp.MustCompile(`^infra/engines/[a-z0-9.-]{1,60}$`)
	commitPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	knownGPUs      = []string{"H100", "L40S", "L4", "A10G"}
)

// ErrUnknownEngine is returned for a name the catalog does not hold.
var ErrUnknownEngine = errors.New("unknown engine")

// ErrNotPublished is returned for an engine whose image is not published yet.
var ErrNotPublished = errors.New("engine is not published yet")

// Load reads and verifies the embedded catalog.
func Load() (Catalog, error) {
	raw, err := files.ReadFile("catalog.json")
	if err != nil {
		return Catalog{}, err
	}
	return parse(raw, files.ReadFile)
}

func parse(raw []byte, read func(string) ([]byte, error)) (Catalog, error) {
	var c Catalog
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&c); err != nil {
		return Catalog{}, fmt.Errorf("engine catalog: %w", err)
	}
	if c.SchemaVersion != 1 || !strings.Contains(c.SmokeModel.Repository, "/") || !commitPattern.MatchString(c.SmokeModel.Revision) {
		return Catalog{}, errors.New("engine catalog: unsupported schema or smoke model")
	}
	seen := map[string]bool{}
	for i := range c.Engines {
		e := &c.Engines[i]
		if seen[e.Ref] {
			return Catalog{}, fmt.Errorf("engine catalog: %s listed twice", e.Ref)
		}
		seen[e.Ref] = true
		if err := e.verify(read); err != nil {
			return Catalog{}, fmt.Errorf("engine catalog: %s: %w", e.Ref, err)
		}
	}
	return c, nil
}

// verify checks an entry against its own name and its pinned registry documents.
func (e Engine) verify(read func(string) ([]byte, error)) error {
	m := refPattern.FindStringSubmatch(e.Ref)
	if m == nil || m[1] != e.Engine || !strings.HasPrefix(e.Version, m[2]+".") || !versionPattern.MatchString(e.Version) {
		return errors.New("name must be <engine>@<major.minor>-cu<NN> matching engine and version")
	}
	cuda, err := appspec.ParseCUDAVersion(e.CUDA)
	if err != nil || fmt.Sprintf("%d", cuda.Major*10+cuda.Minor) != m[3] && fmt.Sprintf("%d", cuda.Major) != m[3] {
		return fmt.Errorf("CUDA %q does not match the name's cu%s", e.CUDA, m[3])
	}
	if len(e.GPUTypes) == 0 {
		return errors.New("no GPU types")
	}
	for _, g := range e.GPUTypes {
		if !slices.Contains(knownGPUs, g) {
			return fmt.Errorf("unknown GPU type %q", g)
		}
	}
	if _, err := e.proof(e.Upstream.Image, e.Upstream.Proof, read); err != nil {
		return fmt.Errorf("upstream: %w", err)
	}
	ids := map[string]bool{}
	for _, f := range e.Fixes {
		if !fixIDPattern.MatchString(f.ID) || ids[f.ID] || len(f.Why) < 20 {
			return fmt.Errorf("fix %q needs a unique id and a reason", f.ID)
		}
		ids[f.ID] = true
	}
	if (len(e.Fixes) > 0) != (e.Build != "") || (e.Build != "" && !buildPath.MatchString(e.Build)) {
		return errors.New("an entry with fixes names its build context under infra/engines, and only then")
	}
	switch e.Status {
	case StatusPendingBuild:
		if e.Image != "" || e.Proof != "" || len(e.Fixes) == 0 {
			return errors.New("a pending build has fixes and no image yet")
		}
		return nil
	case StatusProven, StatusPublished:
	default:
		return fmt.Errorf("unknown status %q", e.Status)
	}
	if e.Status == StatusProven && e.Evidence == "" {
		return errors.New("a proven engine names its evidence")
	}
	if len(e.Fixes) == 0 && e.Image != e.Upstream.Image {
		return errors.New("an engine without fixes runs its upstream image")
	}
	if len(e.Fixes) > 0 && e.Image == e.Upstream.Image {
		return errors.New("an engine with fixes runs its published fix layer, not the upstream image")
	}
	proof, err := e.proof(e.Image, e.Proof, read)
	if err != nil {
		return fmt.Errorf("image: %w", err)
	}
	if len(e.Fixes) > 0 {
		upstream, err := e.proof(e.Upstream.Image, e.Upstream.Proof, read)
		if err != nil {
			return fmt.Errorf("upstream: %w", err)
		}
		if err := builtFrom(*proof, *upstream, e); err != nil {
			return err
		}
	}
	image, err := proof.CUDA()
	if err != nil || image == nil || image.Version != cuda {
		return fmt.Errorf("image config does not declare CUDA %s", e.CUDA)
	}
	return nil
}

// proof reads a pinned proof and verifies it resolves the digest-pinned image.
func (e Engine) proof(image, path string, read func(string) ([]byte, error)) (*appspec.ImageProof, error) {
	if !proofPath.MatchString(path) {
		return nil, fmt.Errorf("invalid proof path %q", path)
	}
	raw, err := read(path)
	if err != nil {
		return nil, err
	}
	var p appspec.ImageProof
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("proof %s: %w", path, err)
	}
	if _, err := p.Resolve(image); err != nil {
		return nil, fmt.Errorf("proof %s does not verify %s: %w", path, image, err)
	}
	return &p, nil
}

// Lookup returns a catalog entry by name.
func (c Catalog) Lookup(ref string) (Engine, error) {
	for _, e := range c.Engines {
		if e.Ref == ref {
			return e, nil
		}
	}
	names := make([]string, 0, len(c.Engines))
	for _, e := range c.Engines {
		names = append(names, e.Ref)
	}
	return Engine{}, fmt.Errorf("%w %q; the catalog has %s", ErrUnknownEngine, ref, strings.Join(names, ", "))
}

// Resolved is an engine ready to deploy: its image and the verified registry documents the
// deploy sends as the image proof.
type Resolved struct {
	Engine Engine
	Image  string
	Proof  appspec.ImageProof
	CUDA   appspec.CUDAVersion
}

// Resolve returns a published engine's image and proof.
func (c Catalog) Resolve(ref string) (Resolved, error) {
	e, err := c.Lookup(ref)
	if err != nil {
		return Resolved{}, err
	}
	if e.Image == "" {
		alternative := c.Alternative(e)
		hint := ""
		if alternative != "" {
			hint = "; use " + alternative + " meanwhile"
		}
		return Resolved{}, fmt.Errorf("%w: %s (%s)%s", ErrNotPublished, ref, e.Status, hint)
	}
	p, err := e.proof(e.Image, e.Proof, files.ReadFile)
	if err != nil {
		return Resolved{}, err
	}
	v, _ := appspec.ParseCUDAVersion(e.CUDA)
	return Resolved{Engine: e, Image: e.Image, Proof: *p, CUDA: v}, nil
}

// Alternative names another published engine of the same kind, preferring proven ones.
func (c Catalog) Alternative(e Engine) string {
	best := ""
	for _, o := range c.Engines {
		if o.Engine != e.Engine || o.Ref == e.Ref || o.Image == "" {
			continue
		}
		if best == "" || o.Status == StatusProven {
			best = o.Ref
		}
	}
	return best
}

// ForDriver returns the published engines of a kind whose CUDA major a driver supporting
// driverMax runs, newest version first: the suggestion when an image is too new for the fleet.
func (c Catalog) ForDriver(engine string, driverMax appspec.CUDAVersion) []Engine {
	var out []Engine
	for _, e := range c.Engines {
		v, err := appspec.ParseCUDAVersion(e.CUDA)
		if e.Engine != engine || e.Image == "" || err != nil || !driverMax.Runs(v) {
			continue
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Engine) int { return compareVersions(b.Version, a.Version) })
	return out
}

func compareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		var x, y int
		fmt.Sscan(as[i], &x)
		fmt.Sscan(bs[i], &y)
		if x != y {
			return x - y
		}
	}
	return len(as) - len(bs)
}

// Suggest names the published engine to use instead of an image too new for a fleet whose
// drivers support CUDA major fleetMajor, when the image is one the catalog carries a kind of
// (by repository name). A proven engine is preferred to a newer one that has not passed its
// smoke test on the fleet, and an engine must be tested on one of gpuTypes when any are given.
// Empty when there is none.
func (c Catalog) Suggest(image string, fleetMajor int, gpuTypes []string) string {
	for _, kind := range []string{"vllm"} {
		if !strings.Contains(image, kind) {
			continue
		}
		var best *Engine
		for _, e := range c.ForDriver(kind, appspec.CUDAVersion{Major: fleetMajor, Minor: 99}) {
			if len(gpuTypes) > 0 && !slices.ContainsFunc(gpuTypes, func(g string) bool { return slices.Contains(e.GPUTypes, g) }) {
				continue
			}
			if best == nil || (e.Status == StatusProven && best.Status != StatusProven) {
				best = &e
			}
		}
		if best != nil {
			return fmt.Sprintf(`the Semafore-tested engine %s (CUDA %s): set "engine": %q in app.json in place of "image"`, best.Ref, best.CUDA, best.Ref)
		}
	}
	return ""
}

// KnownBroken returns the catalog entry whose upstream image is image when that upstream needs
// fixes to start: deploying the raw upstream digest repeats the failure the fix layer removes.
func (c Catalog) KnownBroken(image string) (Engine, bool) {
	for _, e := range c.Engines {
		if len(e.Fixes) > 0 && e.Upstream.Image == image {
			return e, true
		}
	}
	return Engine{}, false
}

// imageConfig is the part of a verified image config that ties a fix layer to its upstream.
type imageConfig struct {
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"config"`
	RootFS struct {
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

// builtFrom checks that a fixed image is the upstream image plus layers: its labels name the
// entry and its upstream digest, and its layers start with every upstream layer.
func builtFrom(image, upstream appspec.ImageProof, e Engine) error {
	var fixed, base imageConfig
	if json.Unmarshal(image.Config, &fixed) != nil || json.Unmarshal(upstream.Config, &base) != nil {
		return errors.New("unreadable image config")
	}
	labels := fixed.Config.Labels
	if labels["ai.semafore.engine"] != e.Ref || labels["ai.semafore.engine.upstream"] != e.Upstream.Image {
		return errors.New("the fixed image's labels do not name this engine and its upstream digest")
	}
	if len(base.RootFS.DiffIDs) == 0 || len(fixed.RootFS.DiffIDs) <= len(base.RootFS.DiffIDs) ||
		!slices.Equal(fixed.RootFS.DiffIDs[:len(base.RootFS.DiffIDs)], base.RootFS.DiffIDs) {
		return errors.New("the fixed image's layers do not start with the upstream image's layers")
	}
	return nil
}
