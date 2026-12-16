package main

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/appartifact"
)

type styledBuffer struct {
	bytes.Buffer
	mode term.Mode
}

func (b *styledBuffer) termMode() term.Mode { return b.mode }

// measuredFake is fakeDeploySteps plus the measurements the real steps make.
type measuredFake struct {
	*fakeDeploySteps
	measured *deployMeasured
}

func (f measuredFake) measures() *deployMeasured { return f.measured }

var updateGolden = flag.Bool("update-golden", false, "rewrite cmd/sema-app testdata golden files")

// Measured times differ per run; the golden file records them as T.
var elapsedAtEnd = regexp.MustCompile(`(?m) +(\d+ms|\d+\.\d+s|\d+m\d\ds)$`)

func normalizeScreen(s string) string {
	s = elapsedAtEnd.ReplaceAllString(s, " T")
	return regexp.MustCompile(`Total     \S+`).ReplaceAllString(s, "Total     T")
}

func TestDeployStyledScreen(t *testing.T) {
	dir := writeDeployProject(t, nil, map[string]string{"Dockerfile": "FROM scratch\n"})
	built := "registry.example.test/team/my-app@sha256:" + strings.Repeat("2", 64)
	steps := measuredFake{
		fakeDeploySteps: &fakeDeploySteps{builtImage: built, proof: []byte(`{"proof":true}`),
			statuses: []deployedStatus{startingStatus("image_pull"), readyStatus()}},
		measured: &deployMeasured{},
	}
	plan, err := loadDeployPlan(dir, deployOptions{org: "org_a", registry: "registry.example.test/team", timeout: 2e9, poll: 1e6})
	if err != nil {
		t.Fatal(err)
	}
	plan.trace = newDeployTrace(dir, "", &bytes.Buffer{})
	// What a real build of four steps with two cache hits reports, set when the build runs.
	steps.fakeDeploySteps.onBuild = func() { steps.measured.buildSteps, steps.measured.buildCached = 4, 2 }
	out := &styledBuffer{mode: term.Mode{Unicode: true}}
	if _, err := runDeployFlow(context.Background(), plan, steps, out); err != nil {
		t.Fatal(err)
	}
	got := normalizeScreen(out.String())
	path := filepath.Join("testdata", "deploy_styled.golden")
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update-golden)", err)
	}
	if got != string(want) {
		t.Fatalf("styled deploy differs:\n%s\nwant:\n%s", got, want)
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if term.Visible(line) > term.Width {
			t.Errorf("%d columns: %q", term.Visible(line), line)
		}
	}
}

func TestUploadDetail(t *testing.T) {
	files := func(offsets ...int64) []appartifact.UploadFile {
		var out []appartifact.UploadFile
		for _, offset := range offsets {
			f := appartifact.UploadFile{Offset: offset}
			f.Size = 600_000_000
			out = append(out, f)
		}
		return out
	}
	for _, tc := range []struct {
		report *artifactUploadReport
		want   string
	}{
		{nil, ""},
		{&artifactUploadReport{InitialFiles: files(0, 0), AcceptedBytes: 1_200_000_000}, "1.20 GB sent"},
		{&artifactUploadReport{InitialFiles: files(600_000_000, 600_000_000), InitialComplete: true}, "1.20 GB, all already uploaded"},
		{&artifactUploadReport{InitialFiles: files(600_000_000, 100_000_000), AcceptedBytes: 500_000_000}, "1.20 GB, 500.0 MB sent, 700.0 MB already uploaded"},
	} {
		if got := (&deployMeasured{upload: tc.report}).uploadDetail(); got != tc.want {
			t.Errorf("uploadDetail = %q, want %q", got, tc.want)
		}
	}
	var none *deployMeasured
	if none.uploadDetail() != "" || none.buildDetail() != "" {
		t.Fatal("no measurement must show no detail")
	}
}

func TestByteSize(t *testing.T) {
	for n, want := range map[int64]string{950: "950 B", 12_400: "12.4 kB", 1_200_000_000: "1.20 GB", 58_300_000: "58.3 MB"} {
		if got := byteSize(n); got != want {
			t.Errorf("byteSize(%d) = %q, want %q", n, got, want)
		}
	}
}
