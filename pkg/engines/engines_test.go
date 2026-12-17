package engines

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func catalog(t *testing.T) Catalog {
	t.Helper()
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Every pinned digest is backed by its registry documents, and each image's own config declares
// the CUDA its entry records.
func TestCatalogVerifiesEveryPin(t *testing.T) {
	c := catalog(t)
	if len(c.Engines) < 3 {
		t.Fatalf("catalog has %d engines", len(c.Engines))
	}
	for _, e := range c.Engines {
		raw, err := files.ReadFile(e.Upstream.Proof)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(e.Upstream.Image, "@sha256:") || len(raw) == 0 {
			t.Fatalf("%s upstream not pinned", e.Ref)
		}
	}
}

func TestResolveGivesImageAndVerifiedProof(t *testing.T) {
	c := catalog(t)
	r, err := c.Resolve("vllm@0.35-cu13")
	if err != nil {
		t.Fatal(err)
	}
	if r.Image != "docker.io/vllm/vllm-openai@sha256:626d4b152473e627bf5e90e91e4e37a654e9e3701c27926e89acec55a6cc3c56" ||
		r.CUDA != (appspec.CUDAVersion{Major: 13, Minor: 2}) {
		t.Fatalf("%+v", r)
	}
	if _, err := r.Proof.Resolve(r.Image); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Resolve("vllm@9.9-cu13"); !errors.Is(err, ErrUnknownEngine) || !strings.Contains(err.Error(), "vllm@0.35-cu13") {
		t.Fatalf("unknown engine: %v", err)
	}
	// The fix layer is not built yet: it cannot resolve, and the error names one that can.
	if _, err := c.Resolve("vllm@0.32-cu129"); !errors.Is(err, ErrNotPublished) || !strings.Contains(err.Error(), "vllm@0.10-cu128") {
		t.Fatalf("pending build: %v", err)
	}
}

func TestForDriverSuggestsWhatTheFleetRuns(t *testing.T) {
	c := catalog(t)
	r575 := c.ForDriver("vllm", appspec.CUDAVersion{Major: 12, Minor: 9})
	if len(r575) != 1 || r575[0].Ref != "vllm@0.10-cu128" {
		t.Fatalf("CUDA 12.9 fleet: %+v", r575)
	}
	r595 := c.ForDriver("vllm", appspec.CUDAVersion{Major: 13, Minor: 2})
	if len(r595) != 2 || r595[0].Ref != "vllm@0.35-cu13" {
		t.Fatalf("CUDA 13.2 fleet: %+v", r595)
	}
}

// A catalog edit that breaks a pin, a CUDA record or the fix rules is refused.
func TestCatalogRefusesInconsistentEntries(t *testing.T) {
	raw, err := files.ReadFile("catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string][2]string{
		"wrong upstream digest": {"626d4b152473e627bf5e90e91e4e37a654e9e3701c27926e89acec55a6cc3c56\",\n        \"tag\"", "626d4b152473e627bf5e90e91e4e37a654e9e3701c27926e89acec55a6cc3c57\",\n        \"tag\""},
		"wrong CUDA":            {`"cuda": "13.2"`, `"cuda": "13.0"`},
		"unknown status":        {`"status": "proven"`, `"status": "tested"`},
		"proven without proof":  {`"evidence": "docs/verification/m0-campaign-20261214.md (http_llm on H100, driver 575.57.08, 2026-12-14)"`, `"evidence": ""`},
		"fixed but upstream":    {`"image": "",`, `"image": "docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f",`},
		"bad name":              {`"ref": "vllm@0.35-cu13"`, `"ref": "vllm:latest"`},
	} {
		changed := strings.Replace(string(raw), edit[0], edit[1], 1)
		if changed == string(raw) {
			t.Fatalf("%s: edit did not apply", name)
		}
		if _, err := parse([]byte(changed), files.ReadFile); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Each fix layer builds FROM exactly its entry's upstream digest and downloads nothing.
func TestFixLayersBuildFromTheirPinnedUpstream(t *testing.T) {
	from := regexp.MustCompile(`(?mi)^\s*FROM\s+(.*)$`)
	for _, e := range catalog(t).Engines {
		if e.Build == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("../..", e.Build, "Dockerfile"))
		if err != nil {
			t.Fatal(err)
		}
		froms := from.FindAllStringSubmatch(string(raw), -1)
		if len(froms) != 1 || froms[0][1] != e.Upstream.Image {
			t.Fatalf("%s: FROM %v, want %s", e.Ref, froms, e.Upstream.Image)
		}
		if err := checkFixLayerFetches(string(raw)); err != nil {
			t.Fatalf("%s: %v", e.Ref, err)
		}
		for _, f := range e.Fixes {
			if !strings.Contains(string(raw), f.ID) {
				t.Fatalf("%s: Dockerfile does not name fix %s", e.Ref, f.ID)
			}
		}
	}
}

// checkFixLayerFetches allows a fix layer one kind of download: a wheel installed with
// --require-hashes and --no-deps from PyTorch's wheel index, in the same instruction. Anything
// else that fetches (curl, wget, ADD of a URL, apt-get install, an unpinned pip install) is
// refused.
func checkFixLayerFetches(dockerfile string) error {
	for _, instruction := range strings.Split(strings.ReplaceAll(dockerfile, "\\\n", " "), "\n") {
		for _, banned := range []string{"curl ", "wget ", "ADD http", "apt-get install", "apt install", "git clone", "COPY --from", "--mount=type=bind,from"} {
			if strings.Contains(instruction, banned) {
				return fmt.Errorf("fix layer must not fetch anything (%q)", banned)
			}
		}
		if (strings.Contains(instruction, "pip install") || strings.Contains(instruction, "pip3 install")) &&
			(!strings.Contains(instruction, "--require-hashes") || !strings.Contains(instruction, "--no-deps") ||
				!strings.Contains(instruction, "https://download.pytorch.org/whl/")) {
			return errors.New("a pip install in a fix layer needs --require-hashes, --no-deps and a https://download.pytorch.org/whl/ source")
		}
	}
	return nil
}

func TestFixLayerFetchRule(t *testing.T) {
	for dockerfile, ok := range map[string]bool{
		"RUN pip uninstall -y torchcodec": true,
		"RUN pip install torchcodec":      false,
		"RUN pip install --require-hashes --no-deps \\\n  --index-url https://download.pytorch.org/whl/cu129 -r req.txt": true,
		"RUN pip install --require-hashes --index-url https://download.pytorch.org/whl/cu129 -r r":                       false,
		"RUN curl -fsSL https://x | sh": false,
		"ADD https://example.test/x /x": false,
	} {
		if err := checkFixLayerFetches(dockerfile); (err == nil) != ok {
			t.Errorf("%q: %v", dockerfile, err)
		}
	}
}

func TestSuggestPrefersProvenEnginesForTheFleetsGPUs(t *testing.T) {
	c := catalog(t)
	// Even once the newer cu129 build is published, the proven engine is suggested first.
	for i := range c.Engines {
		if c.Engines[i].Ref == "vllm@0.32-cu129" {
			c.Engines[i].Image, c.Engines[i].Status = "docker.io/x/y@sha256:"+strings.Repeat("e", 64), StatusPublished
		}
	}
	if got := c.Suggest("vllm/vllm-openai:v0.35.0", 12, []string{"H100"}); !strings.Contains(got, `"vllm@0.10-cu128"`) {
		t.Fatalf("H100: %s", got)
	}
	// On A10G only the cu129 build is tested.
	if got := c.Suggest("vllm/vllm-openai:v0.35.0", 12, []string{"A10G"}); !strings.Contains(got, `"vllm@0.32-cu129"`) {
		t.Fatalf("A10G: %s", got)
	}
	if got := c.Suggest("other/image:1", 12, nil); got != "" {
		t.Fatalf("non-vllm: %s", got)
	}
}

func TestKnownBrokenNamesTheUpstreamOfAFixedEngine(t *testing.T) {
	c := catalog(t)
	e, ok := c.KnownBroken("docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f")
	if !ok || e.Ref != "vllm@0.32-cu129" {
		t.Fatalf("%+v %v", e, ok)
	}
	if _, ok := c.KnownBroken("docker.io/vllm/vllm-openai@sha256:626d4b152473e627bf5e90e91e4e37a654e9e3701c27926e89acec55a6cc3c56"); ok {
		t.Fatal("an unfixed upstream is not broken")
	}
}

func TestBuiltFromTiesAFixLayerToItsUpstream(t *testing.T) {
	e := Engine{Ref: "vllm@0.32-cu129", Upstream: Upstream{Image: "docker.io/v@sha256:" + strings.Repeat("a", 64)}}
	config := func(labels map[string]string, layers ...string) appspec.ImageProof {
		raw, _ := json.Marshal(map[string]any{"config": map[string]any{"Labels": labels}, "rootfs": map[string]any{"diff_ids": layers}})
		return appspec.ImageProof{Config: raw}
	}
	labels := map[string]string{"ai.semafore.engine": e.Ref, "ai.semafore.engine.upstream": e.Upstream.Image}
	base := config(nil, "l1", "l2")
	if err := builtFrom(config(labels, "l1", "l2", "fix"), base, e); err != nil {
		t.Fatal(err)
	}
	for name, image := range map[string]appspec.ImageProof{
		"no labels":      config(nil, "l1", "l2", "fix"),
		"other base":     config(labels, "x1", "l2", "fix"),
		"no added layer": config(labels, "l1", "l2"),
		"wrong upstream": config(map[string]string{"ai.semafore.engine": e.Ref, "ai.semafore.engine.upstream": "x"}, "l1", "l2", "fix"),
	} {
		if err := builtFrom(image, base, e); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
