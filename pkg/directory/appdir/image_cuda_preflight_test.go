package appdir

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// vllmProof reads one of the exact public vLLM image proofs from the 2026-12-16 deploy:
// "cu132" is v0.35.0 (CUDA 13.2.1), "cu129" the CUDA 12.9 build that replaced it.
func vllmProof(t *testing.T, build string) (*appspec.ImageProof, string) {
	t.Helper()
	name := map[string]string{"cu132": "vllm-openai-v0.35.0-cu132", "cu129": "vllm-openai-cu129"}[build]
	raw, err := os.ReadFile("../../appspec/testdata/" + name + ".image-proof.json")
	if err != nil {
		t.Fatal(err)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(raw, &proof); err != nil {
		t.Fatal(err)
	}
	return &proof, fmt.Sprintf("docker.io/vllm/vllm-openai@sha256:%x", sha256.Sum256(proof.Root))
}

// h100Fleet is the 2026-12-16 fleet: H100 workers whose image pins driver 575.57.08 (CUDA 12.9).
func h100Fleet() []PlacementCUDA {
	return []PlacementCUDA{
		{Name: "nebius-h100", Provider: "nebius", GPU: appspec.GPU{Type: "H100", Count: 1}, DriverMax: appspec.CUDAVersion{Major: 12, Minor: 9}},
		{Name: "aws-l4", Provider: "aws", GPU: appspec.GPU{Type: "L4", Count: 1}, DriverMax: appspec.CUDAVersion{Major: 13, Minor: 0}},
		{Name: "aws-cpu", Provider: "aws"},
	}
}

func h100Spec() appspec.Spec {
	return appspec.Spec{GPU: appspec.GPU{Type: "H100", Count: 1}, Placement: &appspec.Placement{Providers: []string{"nebius"}}}
}

func TestImageCUDAPreflightRefusesTheCUDA13ImageOnCUDA12Workers(t *testing.T) {
	cu132, _ := vllmProof(t, "cu132")
	err := CheckImageCUDA(h100Spec(), cu132, h100Fleet())
	var refused *ImageCUDAError
	if !errors.Is(err, ErrImageCUDA) || !errors.As(err, &refused) {
		t.Fatalf("CUDA 13.2 image on CUDA 12.9 H100s: %v", err)
	}
	for _, want := range []string{
		"vllm/vllm-openai:v0.35.0 is built for CUDA 13.2 (CUDA_VERSION=13.2.1 in its image config)",
		"supports at most CUDA 12 (nebius-h100: driver supports CUDA 12.9)",
		// ADR-147: the suggestion is the catalog engine that runs on the fleet (no v0.35.0-cu129
		// tag exists upstream).
		`set "engine": "vllm@0.10-cu128" in app.json`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message lacks %q:\n%s", want, err)
		}
	}
	if strings.Contains(err.Error(), "aws-l4") {
		t.Errorf("message names a placement that cannot run the revision: %s", err)
	}
}

func TestImageCUDAPreflightAllowsWhatCouldRun(t *testing.T) {
	cu132, _ := vllmProof(t, "cu132")
	cu129, _ := vllmProof(t, "cu129")
	anyGPU := appspec.Spec{GPU: appspec.GPU{Type: "H100", Count: 1}, Placement: &appspec.Placement{GPUTypes: []string{"L4"}}}
	unknown := append(h100Fleet(), PlacementCUDA{Name: "nebius-h100-new", Provider: "nebius", GPU: appspec.GPU{Type: "H100", Count: 1}})
	forward := h100Fleet()
	forward[0].ForwardCompatibleMajor = 13
	pool := append(h100Fleet(), PlacementCUDA{Name: "pool", Provider: "hostpool", AnyRevision: true})
	for name, tc := range map[string]struct {
		spec  appspec.Spec
		proof *appspec.ImageProof
		fleet []PlacementCUDA
	}{
		"the CUDA 12.9 build":                  {h100Spec(), cu129, h100Fleet()},
		"a placement with a new enough driver": {anyGPU, cu132, h100Fleet()},
		"a candidate with an unknown driver":   {h100Spec(), cu132, unknown},
		"verified forward compatibility":       {h100Spec(), cu132, forward},
		"a placement that does not say":        {h100Spec(), cu132, pool},
		"a CPU revision":                       {appspec.Spec{}, cu132, h100Fleet()},
		"no placement could run it":            {appspec.Spec{GPU: appspec.GPU{Type: "B200", Count: 8}}, cu132, h100Fleet()},
		"no facts":                             {h100Spec(), cu132, nil},
		"no proof":                             {h100Spec(), nil, h100Fleet()},
		"the image's own forward compatibility": {appspec.Spec{GPU: appspec.GPU{Type: "H100", Count: 1},
			Env: []string{"VLLM_ENABLE_CUDA_COMPATIBILITY=1"}}, cu132, h100Fleet()},
	} {
		if err := CheckImageCUDA(tc.spec, tc.proof, tc.fleet); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSetPlacementCUDAStaysOffWithoutAFact(t *testing.T) {
	s := &Store{}
	if err := s.SetPlacementCUDA([]PlacementCUDA{{Name: "pool", Provider: "hostpool", AnyRevision: true}}); err != nil || s.placementCUDA != nil {
		t.Fatalf("no declared driver turned the preflight on: %+v %v", s.placementCUDA, err)
	}
	if err := s.SetPlacementCUDA([]PlacementCUDA{{Name: "x", Provider: "nebius", ForwardCompatibleMajor: 13}}); err == nil {
		t.Fatal("forward compatibility without a driver accepted")
	}
	if err := s.SetPlacementCUDA(h100Fleet()); err != nil || len(s.placementCUDA) != 3 {
		t.Fatalf("%+v %v", s.placementCUDA, err)
	}
}

// The preflight runs on the real stage and deploy paths: the CUDA 13 image is refused before a
// revision exists, the CUDA 12.9 build of the same app stages, and the serving revision is
// untouched either way.
func TestPgImageCUDAPreflightRefusesStageAndDeploy(t *testing.T) {
	f := newPreparedFleet(t)
	if err := f.s.SetPlacementCUDA(h100Fleet()); err != nil {
		t.Fatal(err)
	}
	active := f.active()
	revisions := func() int {
		var n int
		if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_org_revisions WHERE org_id=$1`, f.org).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := revisions()
	gpu := func(build string) (appspec.Spec, *appspec.ImageProof) {
		proof, ref := vllmProof(t, build)
		spec := f.spec
		spec.Image, spec.GPU, spec.Placement = ref, appspec.GPU{Type: "H100", Count: 1}, &appspec.Placement{Providers: []string{"nebius"}}
		return spec, proof
	}
	spec, proof := gpu("cu132")
	// A caller who may not deploy learns nothing about the fleet's drivers.
	if _, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, "not-a-token", f.org, fleetApp, "vision", f.specJSON(spec), f.digest(spec), nil, proof); err == nil || errors.Is(err, ErrImageCUDA) {
		t.Fatalf("an unauthenticated stage reached the preflight: %v", err)
	}
	if _, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, "vision", f.specJSON(spec), f.digest(spec), nil, proof); !errors.Is(err, ErrImageCUDA) {
		t.Fatalf("stage of the CUDA 13 image: %v", err)
	}
	fresh := spec
	fresh.Name = "vision" // a new app's first deploy
	if _, err := f.s.DeployOrgAppWithImageProof(f.ctx, f.key, f.org, "vision", f.specJSON(fresh), f.digest(fresh), nil, proof); !errors.Is(err, ErrImageCUDA) {
		t.Fatalf("deploy of the CUDA 13 image: %v", err)
	}
	if revisions() != before || f.active() != active {
		t.Fatalf("a refused image left a revision or moved the serving one")
	}
	spec, proof = gpu("cu129")
	staged, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, "vision", f.specJSON(spec), f.digest(spec), nil, proof)
	if err != nil || staged.RevisionID == "" {
		t.Fatalf("stage of the CUDA 12.9 build: %+v %v", staged, err)
	}
}

// ADR-146: stage and deploy record the CUDA each GPU revision's image needs, even before any
// placement declares a driver; the allocator then refuses a placement whose declared driver is
// too old for it, so a mixed fleet or a driver rollback cannot start a worker that would exit.
func TestPgImageCUDAIsRecordedAndRoutesPlacements(t *testing.T) {
	f := newPreparedFleet(t)
	need := func(revision string) string {
		var v *string
		if err := f.s.pool.QueryRow(f.ctx, `SELECT image_cuda FROM app_org_revisions WHERE revision_id=$1`, revision).Scan(&v); err != nil {
			t.Fatal(err)
		}
		if v == nil {
			return ""
		}
		return *v
	}
	stage := func(key, build string, env ...string) string {
		proof, ref := vllmProof(t, build)
		spec := f.spec
		spec.Image, spec.GPU, spec.Env = ref, appspec.GPU{Type: "H100", Count: 1}, env
		op, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, key, f.specJSON(spec), f.digest(spec), nil, proof)
		if err != nil {
			t.Fatalf("stage %s: %v", build, err)
		}
		return op.RevisionID
	}
	cu13 := stage("cu13", "cu132")
	if got := need(cu13); got != "13.2" {
		t.Fatalf("CUDA 13 revision recorded %q", got)
	}
	compat := stage("compat", "cu132", "VLLM_ENABLE_CUDA_COMPATIBILITY=1")
	if got := need(compat); got != "" {
		t.Fatalf("a forward-compatible image recorded a need: %q", got)
	}
	route := func(revision string, driver PlacementDriver) error {
		tx, err := f.s.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(f.ctx) }()
		return checkRevisionDriver(f.ctx, tx, revision, driver)
	}
	r575 := PlacementDriver{DriverMax: appspec.CUDAVersion{Major: 12, Minor: 9}}
	r595 := PlacementDriver{DriverMax: appspec.CUDAVersion{Major: 13, Minor: 2}}
	if err := route(cu13, r575); !errors.Is(err, ErrPlacementUnavailable) || !strings.Contains(err.Error(), "needs CUDA 13.2") {
		t.Fatalf("a CUDA 12.9 placement took the CUDA 13 revision: %v", err)
	}
	for name, err := range map[string]error{
		"new driver":           route(cu13, r595),
		"unknown driver":       route(cu13, PlacementDriver{}),
		"forward compatible":   route(compat, r575),
		"verified forward lib": route(cu13, PlacementDriver{DriverMax: r575.DriverMax, ForwardCompatibleMajor: 13}),
		"older revision":       route(f.active(), r575),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
