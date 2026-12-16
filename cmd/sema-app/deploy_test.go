package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

const deployTestImage = "registry.example.test/base@sha256:" + "1111111111111111111111111111111111111111111111111111111111111111"

// fakeDeploySteps records each step and replays a scripted status sequence.
type fakeDeploySteps struct {
	calls        []string
	credential   *appregistry.Credential
	credErr      error
	usedCred     *appregistry.Credential
	builtTag     string
	builtImage   string
	proof        []byte
	uploadSource string
	artifactID   string
	putSpec      []byte
	putProof     []byte
	putArtifact  string
	putErr       error
	statuses     []deployedStatus
	onStatus     func(n int)
	onBuild      func()
	polls        int
}

func (f *fakeDeploySteps) pushCredential(context.Context, string, string) (appregistry.Credential, error) {
	f.calls = append(f.calls, "credential")
	if f.credErr != nil {
		return appregistry.Credential{}, f.credErr
	}
	return *f.credential, nil
}

func (f *fakeDeploySteps) buildAndPublish(_ context.Context, dir, tag string, credential *appregistry.Credential) (string, []byte, error) {
	f.calls = append(f.calls, "build")
	f.builtTag = tag
	f.usedCred = credential
	if f.onBuild != nil {
		f.onBuild()
	}
	return f.builtImage, f.proof, nil
}

func (f *fakeDeploySteps) uploadArtifacts(_ context.Context, org, specPath, source string) (string, error) {
	f.calls = append(f.calls, "upload")
	f.uploadSource = source
	return f.artifactID, nil
}

func (f *fakeDeploySteps) importArtifacts(_ context.Context, org, app string, request appdir.ArtifactImportRequest) (string, error) {
	f.calls = append(f.calls, "import")
	return f.artifactID, nil
}

func (f *fakeDeploySteps) putApp(_ context.Context, org, app string, spec, proof []byte, artifactID string) (deployedStatus, error) {
	f.calls = append(f.calls, "put")
	f.putSpec, f.putProof, f.putArtifact = spec, proof, artifactID
	if f.putErr != nil {
		return deployedStatus{}, f.putErr
	}
	return deployedStatus{OrgAppStatus: appdir.OrgAppStatus{App: app, Version: 2, DesiredRevision: "rev_2", ActiveRevision: "rev_1"}}, nil
}

func (f *fakeDeploySteps) appStatus(context.Context, string, string) (deployedStatus, error) {
	f.polls++
	if f.onStatus != nil {
		f.onStatus(f.polls)
	}
	i := min(f.polls-1, len(f.statuses)-1)
	return f.statuses[i], nil
}

func readyStatus() deployedStatus {
	return deployedStatus{OrgAppStatus: appdir.OrgAppStatus{
		App: "my-app", Version: 2, ActiveRevision: "rev_2", DesiredRevision: "rev_2",
		ReadyReplicas: 1, AvailableSlots: 1, SessionPath: "/v1/apps/my-app/sessions",
	}}
}

func startingStatus(phase string) deployedStatus {
	return deployedStatus{
		OrgAppStatus: appdir.OrgAppStatus{App: "my-app", ActiveRevision: "rev_1", DesiredRevision: "rev_2", StartingReplicas: 1},
		Runtime:      &appdir.OrgAppRuntime{Replicas: []appdir.AppReplicaRuntime{{RevisionID: "rev_2", Phase: "starting", StartupPhase: phase}}},
	}
}

func writeDeployProject(t *testing.T, mutate func(*appspec.Spec), files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	spec := appspec.Spec{
		Name: "my-app", Image: deployTestImage, Command: []string{"python", "-u", "/app/server.py"},
		Port: 8765, Path: "/echo", Protocol: "websocket",
		Health:             appspec.Health{Path: "/health", StartupTimeoutS: 30},
		SessionsPerReplica: 1, Session: appspec.Session{IdleTimeoutS: 30, MaxDurationS: 3600},
		Recycle: "restart_after_session", Scaling: appspec.Scaling{MinWarm: 1, MaxReplicas: 1},
	}
	if mutate != nil {
		mutate(&spec)
	}
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, projectSpecFile), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func testDeployPlan(t *testing.T, dir string) deployPlan {
	t.Helper()
	plan, err := loadDeployPlan(dir, deployOptions{org: "org_a", timeout: 2 * time.Second, poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestDeployPinnedImageWaitsUntilReady(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	before, _ := os.ReadFile(filepath.Join(dir, projectSpecFile))
	steps := &fakeDeploySteps{statuses: []deployedStatus{startingStatus("image_pull"), startingStatus("application_startup"), readyStatus()}}
	var out bytes.Buffer
	if _, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Join(steps.calls, ",") != "put" {
		t.Fatalf("steps = %v, want only put", steps.calls)
	}
	if !bytes.Equal(steps.putSpec, before) {
		t.Fatal("the deployed spec is not the project's app.json")
	}
	after, _ := os.ReadFile(filepath.Join(dir, projectSpecFile))
	if !bytes.Equal(before, after) {
		t.Fatal("deploy changed app.json without a build")
	}
	text := out.String()
	for _, want := range []string{"image_pull", "application_startup", "my-app is live", "/v1/apps/my-app/sessions", "sema-app app logs --follow"} {
		if !strings.Contains(text, want) {
			t.Errorf("output does not mention %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "image_pull") != 1 {
		t.Errorf("a repeated phase was printed more than once:\n%s", text)
	}
}

func TestDeployBuildsPublishesAndPinsTheImage(t *testing.T) {
	dir := writeDeployProject(t, nil, map[string]string{"Dockerfile": "FROM scratch\n"})
	built := "registry.example.test/team/my-app@sha256:" + strings.Repeat("2", 64)
	steps := &fakeDeploySteps{builtImage: built, proof: []byte(`{"proof":true}`), statuses: []deployedStatus{readyStatus()}}
	plan, err := loadDeployPlan(dir, deployOptions{org: "org_a", registry: "registry.example.test/team", timeout: time.Second, poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runDeployFlow(context.Background(), plan, steps, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(steps.calls, ",") != "build,put" || steps.usedCred != nil {
		t.Fatalf("steps = %v credential = %v", steps.calls, steps.usedCred)
	}
	if !strings.HasPrefix(steps.builtTag, "registry.example.test/team/my-app:") {
		t.Fatalf("tag = %q", steps.builtTag)
	}
	pinned, err := appspec.Load(filepath.Join(dir, projectSpecFile))
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Image != built {
		t.Fatalf("app.json image = %q, want the published digest", pinned.Image)
	}
	var sent appspec.Spec
	if err := json.Unmarshal(steps.putSpec, &sent); err != nil || sent.Image != built {
		t.Fatalf("deployed spec image = %q (%v)", sent.Image, err)
	}
	proof, _ := os.ReadFile(filepath.Join(dir, "image-proof.json"))
	if string(steps.putProof) != `{"proof":true}` || string(proof) != `{"proof":true}` {
		t.Fatalf("proof sent %q, saved %q", steps.putProof, proof)
	}
}

func TestDeployNoBuildUsesPinnedImage(t *testing.T) {
	dir := writeDeployProject(t, nil, map[string]string{"Dockerfile": "FROM scratch\n", "image-proof.json": `{"p":1}`})
	steps := &fakeDeploySteps{statuses: []deployedStatus{readyStatus()}}
	plan, err := loadDeployPlan(dir, deployOptions{org: "org_a", noBuild: true, timeout: time.Second, poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := runDeployFlow(context.Background(), plan, steps, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Join(steps.calls, ",") != "put" || string(steps.putProof) != `{"p":1}` {
		t.Fatalf("steps = %v proof = %q", steps.calls, steps.putProof)
	}
	if !strings.Contains(out.String(), "--no-build") {
		t.Fatalf("output does not say the Dockerfile was skipped:\n%s", out.String())
	}
}

func TestDeployBuildsIntoThePlatformRegistryByDefault(t *testing.T) {
	dir := writeDeployProject(t, nil, map[string]string{"Dockerfile": "FROM scratch\n"})
	credential := &appregistry.Credential{Registry: "127.0.0.1:5000", Repository: "sema/org_a/my-app", Username: "u", Password: "p"}
	built := "127.0.0.1:5000/sema/org_a/my-app@sha256:" + strings.Repeat("3", 64)
	steps := &fakeDeploySteps{credential: credential, builtImage: built, proof: []byte(`{}`), statuses: []deployedStatus{readyStatus()}}
	if _, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(steps.calls, ",") != "credential,build,put" {
		t.Fatalf("steps = %v", steps.calls)
	}
	if !strings.HasPrefix(steps.builtTag, "127.0.0.1:5000/sema/org_a/my-app:deploy-") || steps.usedCred == nil || steps.usedCred.Password != "p" {
		t.Fatalf("tag = %q credential = %+v", steps.builtTag, steps.usedCred)
	}
	pinned, err := appspec.Load(filepath.Join(dir, projectSpecFile))
	if err != nil || pinned.Image != built {
		t.Fatalf("app.json image = %q (%v)", pinned.Image, err)
	}
}

func TestDeployExplainsAMissingPlatformRegistry(t *testing.T) {
	dir := writeDeployProject(t, nil, map[string]string{"Dockerfile": "FROM scratch\n"})
	steps := &fakeDeploySteps{credErr: errors.New("this Semaphore has no platform registry")}
	_, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "--registry") || !strings.Contains(err.Error(), "--no-build") {
		t.Fatalf("err = %v, want both ways forward", err)
	}
	if strings.Join(steps.calls, ",") != "credential" {
		t.Fatalf("steps after a refused credential = %v", steps.calls)
	}
}

func TestDeployUploadsDeclaredWeights(t *testing.T) {
	withArtifacts := func(s *appspec.Spec) {
		s.Artifacts = &appspec.ArtifactManifest{MountPath: "/semaphore/artifacts/model", Files: []appspec.ArtifactFile{{Path: "model.bin", Size: 5, SHA256: "sha256:" + strings.Repeat("a", 64)}}}
	}
	dir := writeDeployProject(t, withArtifacts, map[string]string{"weights/model.bin": "hello"})
	steps := &fakeDeploySteps{artifactID: "art_1", statuses: []deployedStatus{readyStatus()}}
	if _, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(steps.calls, ",") != "upload,put" || steps.putArtifact != "art_1" || steps.uploadSource != filepath.Join(dir, "weights") {
		t.Fatalf("steps = %v artifact = %q source = %q", steps.calls, steps.putArtifact, steps.uploadSource)
	}

	missing := writeDeployProject(t, withArtifacts, nil)
	_, err := loadDeployPlan(missing, deployOptions{org: "org_a", timeout: time.Second, poll: time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "weights") {
		t.Fatalf("err = %v, want guidance naming the weights directory", err)
	}
}

func TestDeployRefusals(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	if _, err := loadDeployPlan(dir, deployOptions{timeout: time.Second, poll: time.Millisecond}); err == nil || !strings.Contains(err.Error(), "org use") {
		t.Fatalf("no org: err = %v", err)
	}
	if _, err := loadDeployPlan(t.TempDir(), deployOptions{org: "org_a", timeout: time.Second, poll: time.Millisecond}); err == nil || !strings.Contains(err.Error(), "init") {
		t.Fatalf("no project: err = %v", err)
	}
	unpinned := writeDeployProject(t, func(s *appspec.Spec) { s.Image = "registry.example.test/app:latest" }, map[string]string{"Dockerfile": "FROM scratch\n"})
	if _, err := loadDeployPlan(unpinned, deployOptions{org: "org_a", noBuild: true, timeout: time.Second, poll: time.Millisecond}); err == nil || !strings.Contains(err.Error(), "--no-build") {
		t.Fatalf("unpinned with --no-build: err = %v", err)
	}
	if _, err := loadDeployPlan(unpinned, deployOptions{org: "org_a", timeout: time.Second, poll: time.Millisecond}); err != nil {
		t.Fatalf("an unpinned image with a Dockerfile must build: %v", err)
	}
}

func TestDeployStopsOnPlacementBlock(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	blocked := startingStatus("")
	blocked.Runtime.PlacementBlocked = &appdir.PlacementBlock{Revision: "rev_2", Reason: "no allowed provider can serve this revision"}
	steps := &fakeDeploySteps{statuses: []deployedStatus{blocked}}
	_, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "no allowed provider") {
		t.Fatalf("err = %v, want the placement reason", err)
	}
}

func TestDeployShowsNewFailuresOnce(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	failing := startingStatus("application_startup")
	failing.Runtime.RecentFailures = []appdir.DiagnosticFailure{{Revision: "rev_2", Phase: "application_startup", Reason: "health_timeout", At: time.Unix(100, 0)}}
	steps := &fakeDeploySteps{statuses: []deployedStatus{failing, failing, readyStatus()}}
	var out bytes.Buffer
	if _, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "health_timeout") != 1 {
		t.Fatalf("failure printed %d times:\n%s", strings.Count(out.String(), "health_timeout"), out.String())
	}
}

func TestDeployTimeoutLeavesItRunning(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	plan := testDeployPlan(t, dir)
	plan.timeout = 20 * time.Millisecond
	steps := &fakeDeploySteps{statuses: []deployedStatus{startingStatus("image_pull")}}
	_, err := runDeployFlow(context.Background(), plan, steps, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "still running") || !strings.Contains(err.Error(), "sema-app app status") {
		t.Fatalf("err = %v, want a timeout that says the deploy continues", err)
	}
}

func TestDeployInterruptLeavesItRunning(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	steps := &fakeDeploySteps{statuses: []deployedStatus{startingStatus("image_pull")}, onStatus: func(n int) {
		if n == 2 {
			cancel()
		}
	}}
	var out bytes.Buffer
	if _, err := runDeployFlow(ctx, testDeployPlan(t, dir), steps, &out); err != nil {
		t.Fatalf("err = %v, want nil after an interrupt", err)
	}
	if !strings.Contains(out.String(), "continues") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestDeployReportsAPIFailure(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	steps := &fakeDeploySteps{putErr: errors.New("quota exceeded")}
	_, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "quota exceeded") || steps.polls != 0 {
		t.Fatalf("err = %v polls = %d", err, steps.polls)
	}
}

func TestDeployPinsTheWeightsManifestFromTheDirectory(t *testing.T) {
	emptyManifest := func(s *appspec.Spec) {
		s.Artifacts = &appspec.ArtifactManifest{MountPath: "/semaphore/artifacts/model"}
	}
	dir := writeDeployProject(t, emptyManifest, map[string]string{
		"weights/config.json":                   `{"a":1}`,
		"weights/sub/model.bin":                 "weights!",
		"weights/.cache/huggingface/x.metadata": "ignored",
	})
	plan := testDeployPlan(t, dir)
	steps := &fakeDeploySteps{artifactID: "art_1", statuses: []deployedStatus{readyStatus()}}
	var out bytes.Buffer
	if _, err := runDeployFlow(context.Background(), plan, steps, &out); err != nil {
		t.Fatal(err)
	}
	pinned, err := appspec.Load(filepath.Join(dir, projectSpecFile))
	if err != nil {
		t.Fatal(err)
	}
	files := pinned.Artifacts.Files
	if len(files) != 2 || files[0].Path != "config.json" || files[1].Path != "sub/model.bin" || files[1].Size != 8 ||
		files[1].SHA256 != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("weights!"))) {
		t.Fatalf("pinned manifest = %+v", files)
	}
	if !strings.Contains(out.String(), "Pinned 2 weight files") {
		t.Fatalf("output does not report the pin:\n%s", out.String())
	}
	var sent appspec.Spec
	if err := json.Unmarshal(steps.putSpec, &sent); err != nil || len(sent.Artifacts.Files) != 2 {
		t.Fatalf("deployed spec manifest = %+v (%v)", sent.Artifacts, err)
	}

	// Changing a weight file re-pins it on the next deploy.
	if err := os.WriteFile(filepath.Join(dir, "weights/sub/model.bin"), []byte("weights v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan = testDeployPlan(t, dir)
	if _, err := runDeployFlow(context.Background(), plan, &fakeDeploySteps{artifactID: "art_2", statuses: []deployedStatus{readyStatus()}}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	again, _ := appspec.Load(filepath.Join(dir, projectSpecFile))
	if again.Artifacts.Files[1].Size != 10 {
		t.Fatalf("changed weights were not re-pinned: %+v", again.Artifacts.Files)
	}
}

func TestDeployRefusesASymlinkInWeights(t *testing.T) {
	emptyManifest := func(s *appspec.Spec) {
		s.Artifacts = &appspec.ArtifactManifest{MountPath: "/semaphore/artifacts/model"}
	}
	dir := writeDeployProject(t, emptyManifest, map[string]string{"weights/real.bin": "x"})
	if err := os.Symlink("/etc/hosts", filepath.Join(dir, "weights", "link.bin")); err != nil {
		t.Fatal(err)
	}
	_, err := loadDeployPlan(dir, deployOptions{org: "org_a", timeout: time.Second, poll: time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "link.bin") {
		t.Fatalf("err = %v, want a refusal naming the symlink", err)
	}
}
