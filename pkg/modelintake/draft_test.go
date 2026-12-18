package modelintake

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

const testAdapterCommit = "e79666fc3aff9fbffb536cdc1f9ef1dc7ab5de6f"

func draftFor(t *testing.T, repo, dir string) (string, Proposal) {
	t.Helper()
	c := testClients(newFixtures(t))
	in, err := Inspect(t.Context(), c, repo)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := CollectEvidence(t.Context(), c, in)
	if err != nil {
		t.Fatal(err)
	}
	p := Propose(ev, DefaultFamilies())
	d := &FileDrafter{Dir: dir, AdapterCommit: testAdapterCommit, Now: c.Now}
	out, err := d.Draft(t.Context(), in, StoredRelease{ID: "rel_test0001", Repo: repo, Revision: in.Info.SHA, LicenceClass: "needs_review"}, p)
	if err != nil {
		t.Fatal(err)
	}
	return out, p
}

func TestDraftWrappersAreValidAppSpecsOnceThePlaceholdersArePinned(t *testing.T) {
	cases := []struct {
		repo, app, adapter string
		gpus               int
		missingBinding     bool
	}{
		{qwenRepo, "catalog-qwen-qwen3-omni-30b-a3b-instruct-20261217", "vllm-omni-qwen3-omni", 2, false},
		{minicpm, "catalog-openbmb-minicpm-o-4-5-20261217", "", 1, true},
		{haruRepo, "catalog-higurashi-ai-haru-4b-20261217", "", 1, true},
		{ppRepo, "catalog-nvidia-personaplex-7b-v1-20261217", "vllm-omni-personaplex", 1, false},
	}
	root := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.repo, func(t *testing.T) {
			dir, p := draftFor(t, tc.repo, root)
			for _, f := range []string{"app.json", "artifact-source.json", "Dockerfile", "conformance.sh", "REVIEW.md", "release.json"} {
				if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
					t.Fatalf("missing %s: %v", f, err)
				}
			}
			raw, _ := os.ReadFile(filepath.Join(dir, "app.json"))
			pinned := strings.ReplaceAll(string(raw), "PIN_AT_BUILD", strings.Repeat("a", 64))
			for i := 0; strings.Contains(pinned, PlaceholderSHA256); i++ {
				pinned = strings.Replace(pinned, PlaceholderSHA256, fmt.Sprintf("sha256:%064x", i), 1)
			}
			spec, err := appspec.Parse([]byte(pinned))
			if err != nil {
				t.Fatalf("app.json: %v\n%s", err, raw)
			}
			if spec.Name != tc.app || spec.Session.RealtimeAdapter != "2026-12-17" || spec.GPU.Count != tc.gpus ||
				spec.Artifacts == nil || spec.Scaling.MinWarm != 0 {
				t.Fatalf("spec = %+v", spec)
			}
			var src struct {
				HuggingFace struct{ Repository, Revision string } `json:"huggingface"`
			}
			b, _ := os.ReadFile(filepath.Join(dir, "artifact-source.json"))
			if err := json.Unmarshal(b, &src); err != nil || src.HuggingFace.Repository != tc.repo || len(src.HuggingFace.Revision) != 40 {
				t.Fatalf("artifact-source.json = %s", b)
			}
			docker, _ := os.ReadFile(filepath.Join(dir, "Dockerfile"))
			review, _ := os.ReadFile(filepath.Join(dir, "REVIEW.md"))
			if !strings.Contains(string(docker), testAdapterCommit) || !strings.Contains(string(review), "`"+p.Class+"`") {
				t.Fatalf("Dockerfile or REVIEW.md lack the adapter pin or class")
			}
			if tc.adapter != "" && !strings.Contains(string(docker), "--engine "+tc.adapter) {
				t.Fatalf("Dockerfile lacks --engine %s:\n%s", tc.adapter, docker)
			}
			if tc.missingBinding != strings.Contains(string(review), "no adapter binding") {
				t.Fatalf("REVIEW.md binding note wrong:\n%s", review)
			}
		})
	}
}

func TestDraftNeverOverwritesAReviewedDraft(t *testing.T) {
	root := t.TempDir()
	dir, _ := draftFor(t, haruRepo, root)
	review := filepath.Join(dir, "REVIEW.md")
	if err := os.WriteFile(review, []byte("reviewed by hand"), 0o644); err != nil {
		t.Fatal(err)
	}
	again, _ := draftFor(t, haruRepo, root)
	b, _ := os.ReadFile(review)
	if again != dir || string(b) != "reviewed by hand" {
		t.Fatalf("draft rewritten: %s %q", again, b)
	}
}

func TestCatalogNames(t *testing.T) {
	if got := CatalogModelID("openbmb/MiniCPM-o-4_5"); got != "openbmb/minicpm-o-4-5" {
		t.Fatal(got)
	}
	long := "a/" + strings.Repeat("x", 90)
	if got := CatalogAppName(long, "20261217"); len(got) > 63 || !appspec.ValidName(got) {
		t.Fatalf("%q", got)
	}
}
