package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/engines"
)

// engineCatalog is the embedded engine catalog (ADR-149), verified once per process.
var engineCatalog = sync.OnceValues(engines.Load)

// maxSpecFileBytes bounds an app.json read, like appspec.Load.
const maxSpecFileBytes = 64 << 10

// resolveSpecEngine resolves app.json's "engine" to the engine's pinned image and verified image
// proof on the client, before anything is uploaded (ADR-149). A spec without an engine is
// returned unchanged and the catalog is not read.
func resolveSpecEngine(raw []byte) (engines.ResolvedSpec, error) {
	ref, err := engines.SpecEngine(raw)
	if err != nil || ref == "" {
		return engines.ResolvedSpec{Spec: raw}, err
	}
	catalog, err := engineCatalog()
	if err != nil {
		return engines.ResolvedSpec{}, err
	}
	return catalog.ResolveSpec(raw)
}

// loadAppSpec is appspec.Load for a project file that may name an engine.
func loadAppSpec(path string) (appspec.Spec, error) {
	file, err := os.Open(path)
	if err != nil {
		return appspec.Spec{}, fmt.Errorf("app spec: read: %w", err)
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxSpecFileBytes+1))
	if err != nil {
		return appspec.Spec{}, fmt.Errorf("app spec: read: %w", err)
	}
	resolved, err := resolveSpecEngine(raw)
	if err != nil {
		return appspec.Spec{}, err
	}
	return appspec.Parse(resolved.Spec)
}

// withoutEmptyImage drops the `"image": ""` line a struct marshal writes for a spec whose image
// comes from its engine, so a re-written app.json keeps naming only the engine.
func withoutEmptyImage(spec []byte) []byte {
	return bytes.Replace(spec, []byte("\n  \"image\": \"\","), nil, 1)
}

// placementCUDAStep is the optional deploy step that reads the GPU placements' driver facts
// from the API (ADR-149). A server that does not report them leaves the check off.
type placementCUDAStep interface {
	placementCUDA(ctx context.Context, org string) ([]appdir.PlacementCUDA, error)
}

func (s cliDeploySteps) placementCUDA(ctx context.Context, org string) ([]appdir.PlacementCUDA, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client, token, err := organizationAPIClient(ctx, s.base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()
	data, err := requestCLIAPI(ctx, client, http.MethodGet, s.base+"/v1/orgs/"+url.PathEscape(org)+"/capabilities", token, nil, "", true)
	if err != nil {
		return nil, err
	}
	return parsePlacementCUDA(data)
}

func parsePlacementCUDA(data []byte) ([]appdir.PlacementCUDA, error) {
	var reply struct {
		Data struct {
			GPUPlacements []appdir.PlacementCUDAView `json:"gpu_placements"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return nil, errors.New("the API returned invalid capabilities")
	}
	out := make([]appdir.PlacementCUDA, 0, len(reply.Data.GPUPlacements))
	for _, view := range reply.Data.GPUPlacements {
		fact, err := appdir.PlacementCUDAFromView(view)
		if err != nil {
			return nil, err
		}
		out = append(out, fact)
	}
	return out, nil
}

// imageCUDAWarning is the deploy preflight's refusal (ADR-145), computed locally before any
// upload: the message the API would give, naming the catalog engine to use instead. Empty
// when the image fits some placement, names no CUDA, or no placement declares a driver.
func imageCUDAWarning(spec, proof []byte, fleet []appdir.PlacementCUDA) string {
	if len(proof) == 0 || len(fleet) == 0 {
		return ""
	}
	parsed, err := appspec.Parse(spec)
	if err != nil {
		return ""
	}
	var images appspec.ImageProof
	if err := json.Unmarshal(proof, &images); err != nil {
		return ""
	}
	if _, err := images.Resolve(parsed.Image); err != nil {
		return ""
	}
	if err := appdir.CheckImageCUDA(parsed, &images, fleet); err != nil {
		return err.Error()
	}
	return ""
}

// warnImageCUDA shows imageCUDAWarning before weights are uploaded. It never blocks: the API
// decides, and a fact it cannot read leaves the warning off.
func warnImageCUDA(ctx context.Context, plan deployPlan, steps deploySteps, spec, proof []byte, view deployView) {
	warnKnownBroken(spec, view)
	reader, ok := steps.(placementCUDAStep)
	if !ok || len(proof) == 0 {
		return
	}
	fleet, err := reader.placementCUDA(ctx, plan.org)
	if err != nil {
		return
	}
	if warning := imageCUDAWarning(spec, proof, fleet); warning != "" {
		view.step(term.GlyphWarn, "CUDA mismatch", "the API will refuse this image")
		view.line("    " + view.mode.Paint(term.ToneMuted, warning))
		view.plain("Warning: %s", warning)
	}
}

// warnKnownBroken warns when app.json runs the raw upstream image of a catalog engine that needs
// fixes to start (ADR-149): the deploy would repeat the failure the engine's fix layer removes.
func warnKnownBroken(spec []byte, view deployView) {
	parsed, err := appspec.Parse(spec)
	if err != nil {
		return
	}
	catalog, err := engineCatalog()
	if err != nil {
		return
	}
	e, broken := catalog.KnownBroken(parsed.Image)
	if !broken {
		return
	}
	use := e.Ref
	if e.Image == "" {
		use = catalog.Alternative(e)
	}
	warning := fmt.Sprintf("%s is the upstream image of engine %s, which needs fixes to start (%s). Use \"engine\": %q instead of this image.",
		e.Upstream.Tag, e.Ref, fixIDs(e), use)
	view.step(term.GlyphWarn, "Known broken image", e.Upstream.Tag)
	view.line("    " + view.mode.Paint(term.ToneMuted, warning))
	view.plain("Warning: %s", warning)
}

func fixIDs(e engines.Engine) string {
	ids := make([]string, 0, len(e.Fixes))
	for _, f := range e.Fixes {
		ids = append(ids, f.ID)
	}
	return strings.Join(ids, ", ")
}
