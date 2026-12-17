package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/appauth"
	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/diagnostics"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/engines"
)

// deployedStatus is the organization app read the deploy waits on (?view=runtime).
type deployedStatus = appdir.OrgApp

const (
	defaultDeployTimeout = 15 * time.Minute
	deployPollInterval   = 2 * time.Second
	imageProofFile       = "image-proof.json"
	weightsDirectory     = "weights"
)

// deploySteps are the side effects of one `sema-app deploy`, so the flow is testable.
type deploySteps interface {
	// pushCredential asks the API for a platform-registry push credential (ADR-118).
	pushCredential(ctx context.Context, org, app string) (appregistry.Credential, error)
	// buildAndPublish builds and pushes tag; credential nil uses the Docker configuration.
	buildAndPublish(ctx context.Context, dir, tag string, credential *appregistry.Credential) (image string, proof []byte, err error)
	uploadArtifacts(ctx context.Context, org, specPath, source string) (artifactID string, err error)
	importArtifacts(ctx context.Context, org, app string, request appdir.ArtifactImportRequest) (artifactID string, err error)
	putApp(ctx context.Context, org, app string, spec, proof []byte, artifactID string) (deployedStatus, error)
	appStatus(ctx context.Context, org, app string) (deployedStatus, error)
}

// deployOptions are the inputs loadDeployPlan checks.
type deployOptions struct {
	org, registry, weights string
	noBuild                bool
	timeout, poll          time.Duration
}

// deployPlan is everything checked before the first side effect.
type deployPlan struct {
	dir, specPath   string
	raw             []byte
	name            string
	org             string
	registry        string
	build           bool
	dockerfile      bool
	weights         string
	publicImport    *appdir.ArtifactImportRequest
	pinnedWeights   int // weight files newly pinned into app.json; 0 when unchanged
	timeout, poll   time.Duration
	hasArtifacts    bool
	gatewayOverride string
	// engine is the catalog engine app.json names (ADR-147); its image and proof replace
	// app.json's image at upload.
	engine string
	trace  *deployTrace
}

// loadDeployPlan reads the project and refuses, before any build or upload, anything that would
// fail later: no project, no organization, an unpinned image with nothing to build, or declared
// weights with no files. A project with a Dockerfile is built: into the developer's registry
// when one is named, otherwise into the platform registry. --no-build deploys app.json's image.
func loadDeployPlan(dir string, opts deployOptions) (deployPlan, error) {
	org, registry, weights, timeout, poll := opts.org, opts.registry, opts.weights, opts.timeout, opts.poll
	specPath := filepath.Join(dir, projectSpecFile)
	raw, err := os.ReadFile(specPath)
	if errors.Is(err, os.ErrNotExist) {
		return deployPlan{}, errors.New("no app.json here. Create a project with sema-app init NAME, or cd into one")
	}
	if err != nil {
		return deployPlan{}, fmt.Errorf("read %s: %w", specPath, err)
	}
	var spec appspec.Spec
	if err := json.Unmarshal(raw, &spec); err != nil || spec.Name == "" {
		return deployPlan{}, fmt.Errorf("%s must be an app spec with a name", specPath)
	}
	if org == "" {
		return deployPlan{}, errors.New("no organization chosen. Run sema-app auth login, or sema-app org use ORG_ID")
	}
	plan := deployPlan{
		dir: dir, specPath: specPath, raw: raw, name: spec.Name, org: org,
		registry: strings.TrimRight(registry, "/"), timeout: timeout, poll: poll,
		hasArtifacts: spec.Artifacts != nil,
	}
	if info, err := os.Stat(filepath.Join(dir, "Dockerfile")); err == nil && info.Mode().IsRegular() {
		plan.dockerfile = true
	}
	plan.build = plan.dockerfile && !opts.noBuild
	// ADR-147: an engine names its own pinned image, so there is nothing to build.
	if plan.engine, err = engines.SpecEngine(raw); err != nil {
		return deployPlan{}, err
	}
	if plan.engine != "" && plan.build {
		return deployPlan{}, fmt.Errorf("app.json names engine %s, which runs its pinned image, and there is a Dockerfile here. Remove the engine to build your own image, or pass --no-build to deploy the engine", plan.engine)
	}
	if plan.engine != "" {
		plan.build = false
	}
	sourcePath := filepath.Join(dir, artifactSourceFile)
	if _, err := os.Stat(sourcePath); err == nil {
		if spec.Artifacts == nil {
			return deployPlan{}, errors.New("artifact-source.json requires a pinned artifact manifest in app.json")
		}
		if weights != "" {
			return deployPlan{}, errors.New("choose artifact-source.json or --weights, not both")
		}
		request, err := resolveArtifactSource(sourcePath, *spec.Artifacts)
		if err != nil {
			return deployPlan{}, err
		}
		plan.publicImport = &request
	} else if !errors.Is(err, os.ErrNotExist) {
		return deployPlan{}, err
	}
	if plan.hasArtifacts && plan.publicImport == nil {
		if weights == "" {
			weights = filepath.Join(dir, weightsDirectory)
		}
		if info, err := os.Stat(weights); err != nil || !info.IsDir() {
			return deployPlan{}, fmt.Errorf("app.json declares weights, but %s is not a directory. Put the files in ./weights or pass --weights DIR", weights)
		}
		plan.weights = weights
		// The files in the weights directory are the truth: pin their sizes and digests into
		// app.json, like the image digest, so changed weights are re-pinned on the next deploy.
		files, err := weightsManifest(weights)
		if err != nil {
			return deployPlan{}, err
		}
		if !slices.Equal(files, spec.Artifacts.Files) {
			spec.Artifacts.Files = files
			pinned, err := json.MarshalIndent(spec, "", "  ")
			if err != nil {
				return deployPlan{}, err
			}
			if plan.engine != "" {
				// Keep naming the engine, not its digest.
				if pinned, err = engines.WithEngine(withoutEmptyImage(pinned), plan.engine); err != nil {
					return deployPlan{}, err
				}
			}
			raw = append(pinned, '\n')
			plan.raw, plan.pinnedWeights = raw, len(files)
		}
	}
	if !plan.build {
		resolved, err := resolveSpecEngine(raw)
		if err != nil {
			return deployPlan{}, err
		}
		if _, err := appspec.Parse(resolved.Spec); err != nil {
			if plan.dockerfile {
				return deployPlan{}, fmt.Errorf("app.json is not deployable as it is (%v). Drop --no-build so deploy builds your Dockerfile", err)
			}
			return deployPlan{}, fmt.Errorf("app.json is not valid: %w", err)
		}
	}
	return plan, nil
}

// weightsManifest lists every regular file under dir with its size and SHA-256, in path order.
// Hidden entries (such as a download tool's .cache) are skipped; links and other special files
// are refused, because the upload must send exactly the bytes the manifest names.
func weightsManifest(dir string) ([]appspec.ArtifactFile, error) {
	var files []appspec.ArtifactFile
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("weights must be regular files; %s is a link or special file", rel)
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		hash := sha256.New()
		size, err := io.Copy(hash, file)
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		files = append(files, appspec.ArtifactFile{Path: filepath.ToSlash(rel), Size: size, SHA256: fmt.Sprintf("sha256:%x", hash.Sum(nil))})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s has no weight files", dir)
	}
	slices.SortFunc(files, func(a, b appspec.ArtifactFile) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}

func runDeployFlow(ctx context.Context, plan deployPlan, steps deploySteps, out io.Writer) (deployedStatus, error) {
	view := newDeployView(out)
	measured := measuredBy(steps)
	if plan.pinnedWeights > 0 {
		if err := writeFileAtomic(plan.specPath, plan.raw, 0o644); err != nil {
			return deployedStatus{}, err
		}
		view.plain("Pinned %d weight files in app.json", plan.pinnedWeights)
		view.step(term.GlyphDone, "Pinned weights", fmt.Sprintf("%d files added to app.json", plan.pinnedWeights))
	}
	raw, proof, err := prepareDeployImage(ctx, &plan, steps, view)
	if err != nil {
		return deployedStatus{}, err
	}
	warnImageCUDA(ctx, plan, steps, raw, proof, view)
	artifactID := ""
	if plan.publicImport != nil {
		task := view.start("Importing weights", "Importing pinned public artifacts")
		done := plan.trace.phase("artifact_import")
		artifactID, err = steps.importArtifacts(ctx, plan.org, plan.name, *plan.publicImport)
		done(err)
		task.end(err, "Imported weights", "bundle "+shortDigest(artifactID))
		if err != nil {
			return deployedStatus{}, fmt.Errorf("import weights: %w", err)
		}
	} else if plan.hasArtifacts {
		task := view.start("Uploading weights", fmt.Sprintf("Uploading weights from %s (files already uploaded are reused)", plan.weights))
		done := plan.trace.phase("artifact_upload")
		artifactID, err = steps.uploadArtifacts(ctx, plan.org, plan.specPath, plan.weights)
		done(err)
		task.end(err, "Uploaded weights", measured.uploadDetail())
		if err != nil {
			return deployedStatus{}, fmt.Errorf("upload weights: %w", err)
		}
	}
	if plan.trace != nil {
		plan.trace.Artifact = artifactID
	}
	task := view.start("Submitting to "+plan.org, fmt.Sprintf("Deploying %s to %s", plan.name, plan.org))
	done := plan.trace.phase("api_deploy")
	status, err := steps.putApp(ctx, plan.org, plan.name, raw, proof, artifactID)
	done(err)
	if errors.Is(err, errStageRequired) {
		// The app runs another release: stage this one beside it and promote it when ready.
		staged, ok := steps.(stagedDeploySteps)
		if !ok {
			task.end(err, "", "")
			return deployedStatus{}, stageGuidance(plan.name)
		}
		task.end(nil, "Submitted", "the app is running; updating it")
		status, err = runStagedUpdate(ctx, plan, steps, staged, raw, proof, artifactID, view)
	} else {
		plan.trace.status(status)
		task.end(err, "Submitted", revisionDetail(status.DesiredRevision))
		if err != nil {
			return deployedStatus{}, fmt.Errorf("deploy %s: %w", plan.name, err)
		}
		done = plan.trace.phase("wait_for_ready")
		status, err = waitForDeploy(ctx, plan, steps, status, view)
		done(err)
	}
	plan.trace.status(status)
	if plan.trace != nil && err == nil && deployIsLive(status) {
		elapsed := time.Since(plan.trace.began).Seconds()
		plan.trace.ReadySeconds = &elapsed
	}
	return status, err
}

// prepareDeployImage builds and publishes the Dockerfile when a registry is set, pinning the
// published digest into app.json (like a lockfile). Otherwise it deploys app.json's pinned image.
func prepareDeployImage(ctx context.Context, plan *deployPlan, steps deploySteps, view deployView) ([]byte, []byte, error) {
	proofPath := filepath.Join(plan.dir, imageProofFile)
	if !plan.build {
		if plan.engine != "" {
			resolved, err := resolveSpecEngine(plan.raw)
			if err != nil {
				return nil, nil, err
			}
			e := resolved.Engine.Engine
			view.plain("Using engine %s (%s)", e.Ref, resolved.Engine.Image)
			view.step(term.GlyphDone, "Using engine", e.Ref+" · CUDA "+e.CUDA+" · "+shortDigest(resolved.Engine.Image))
			return resolved.Spec, resolved.Proof, nil
		}
		if plan.dockerfile {
			view.plain("Using the pinned image in app.json (--no-build).")
		}
		if spec, err := appspec.Parse(plan.raw); err == nil {
			view.step(term.GlyphDone, "Using pinned image", shortDigest(spec.Image))
		}
		proof, err := readOptionalImageProof(proofPath)
		return plan.raw, proof, err
	}
	stamp := time.Now().UTC().Format("20060102t150405")
	var credential *appregistry.Credential
	tag := fmt.Sprintf("%s/%s:deploy-%s", plan.registry, plan.name, stamp)
	if plan.registry == "" {
		done := plan.trace.phase("registry_credential")
		issued, err := steps.pushCredential(ctx, plan.org, plan.name)
		done(err)
		if err != nil {
			return nil, nil, fmt.Errorf("get a push credential for the platform registry: %w. To use your own registry, pass --registry HOST/NAMESPACE; to deploy app.json's image as is, pass --no-build", err)
		}
		credential = &issued
		tag = fmt.Sprintf("%s/%s:deploy-%s", issued.Registry, issued.Repository, stamp)
	}
	task := view.start("Building image", "Building and publishing "+tag)
	measured := measuredBy(steps)
	if measured != nil && view.styled() {
		// The spinner names the running step; the full log is shown only if the build fails.
		measured.buildLog = io.Discard
		measured.buildStatus = func(stage string) { task.status("Building · " + stage) }
	}
	done := plan.trace.phase("image_prepare")
	image, proof, err := steps.buildAndPublish(ctx, plan.dir, tag, credential)
	done(err)
	task.end(err, "Built and published", measured.buildDetail())
	if err != nil {
		if measured != nil && view.styled() {
			for _, line := range measured.buildTail {
				view.line("    " + view.mode.Paint(term.ToneDim, line))
			}
		}
		return nil, nil, fmt.Errorf("build and publish the image: %w", err)
	}
	var spec appspec.Spec
	if err := json.Unmarshal(plan.raw, &spec); err != nil {
		return nil, nil, err
	}
	spec.Image = image
	pinned, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	pinned = append(pinned, '\n')
	if _, err := appspec.Parse(pinned); err != nil {
		return nil, nil, fmt.Errorf("app.json with the published image is not valid: %w", err)
	}
	if err := writeFileAtomic(plan.specPath, pinned, 0o644); err != nil {
		return nil, nil, err
	}
	if err := writeFileAtomic(proofPath, proof, 0o644); err != nil {
		return nil, nil, err
	}
	view.plain("Pinned %s in app.json", image)
	view.step(term.GlyphDone, "Pinned image", shortDigest(image)+" in app.json")
	plan.raw = pinned
	return pinned, proof, nil
}

func readOptionalImageProof(path string) ([]byte, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return readImageProof(path)
}

// Status reads that fail this many times in a row are reported once with their cause; a
// refusal that cannot fix itself (signed out, app gone) ends the wait after as many.
const statusReadReportAfter = 3

// waitForDeploy polls until the desired revision is active with a free slot. It prints each new
// phase and failure once. An interrupt or timeout leaves the deployment running.
func waitForDeploy(ctx context.Context, plan deployPlan, steps deploySteps, status deployedStatus, view deployView) (deployedStatus, error) {
	return waitForDeployCandidate(ctx, plan, steps, status, view, nil)
}

// waitForDeployCandidate is waitForDeploy that also promotes a staged candidate once it is ready.
func waitForDeployCandidate(ctx context.Context, plan deployPlan, steps deploySteps, status deployedStatus, view deployView, candidate *stagedCandidate) (deployedStatus, error) {
	deadline := time.NewTimer(plan.timeout)
	defer deadline.Stop()
	seen := map[string]bool{}
	failures := 0
	task := view.start("Waiting for a replica", "")
	stopped := func() {
		view.plain("Stopped waiting. The deployment continues; check it with: sema-app app status")
		if hint := candidate.stoppedHint(plan.name); hint != "" {
			view.plain("%s", hint)
		}
		task.stopped("the deployment continues")
		view.line(view.mode.Next("sema-app app status", "check on it"))
	}
	for {
		next, err := steps.appStatus(ctx, plan.org, plan.name)
		if ctx.Err() != nil {
			stopped()
			return status, nil
		}
		if err != nil {
			failures++
			reason := oneLine(err.Error())
			view.plain("  (status read failed, retrying: %s)", reason)
			task.status("Waiting · status read failed, retrying: " + reason)
			if failures == statusReadReportAfter {
				task.println(view.mode.Render(term.Step{Glyph: term.GlyphWarn, Label: "Status reads failing", Detail: reason + " (the deployment continues; Ctrl-C and run sema-app app status to check it)"}))
			}
			if failures >= statusReadReportAfter && statusReadIsFinal(err) {
				task.end(errDeployBlocked, "", "")
				return status, fmt.Errorf("stopped waiting for %s: %w. The deployment continues on the server; check it with: sema-app app status", plan.name, err)
			}
		} else {
			failures = 0
			status = next
			if err := candidate.advance(ctx, plan, view, task); err != nil {
				task.end(errDeployBlocked, "", "")
				return status, err
			}
			if candidate.isLive(status) {
				task.end(nil, "Live", liveDetail(status))
				printDeployLive(view, plan, status)
				return status, nil
			}
			if block := deployBlock(status); block != "" {
				task.end(errDeployBlocked, "", "")
				printStartFailureOutput(ctx, plan, steps, status, view)
				message := fmt.Sprintf("%s cannot start: %s", plan.name, block)
				if hint := candidate.failedHint(plan.name); hint != "" {
					message += ". " + hint
				}
				return status, errors.New(message)
			}
			for _, line := range deployProgress(status) {
				if !seen[line] {
					seen[line] = true
					view.plain("  %s", line)
					if strings.HasPrefix(line, "! ") {
						task.println(view.mode.Render(term.Step{Glyph: term.GlyphWarn, Label: "Replica failed", Detail: strings.TrimPrefix(line, "! ")}))
					} else {
						task.status("Replica " + line)
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			stopped()
			return status, nil
		case <-deadline.C:
			task.end(errDeployBlocked, "", "")
			message := fmt.Sprintf("%s is still running after %s and is not live yet; check it with: sema-app app status (or sema-app app logs --follow)", plan.name, plan.timeout)
			if hint := candidate.stoppedHint(plan.name); hint != "" {
				message += ". " + hint
			}
			return status, timeoutError{message}
		case <-time.After(plan.poll):
		}
	}
}

// startupLogReader reads a revision's latest start-up failure with the app's own output; it
// needs the logs:read permission, so a caller without it just sees no output.
type startupLogReader interface {
	startupLog(ctx context.Context, org, app, revision string) (appdir.StartupFailureLog, error)
}

// printStartFailureOutput shows the end of the app's own output when the crash-loop guard
// stopped the desired revision (ADR-144), marked untrusted and stripped of terminal controls.
func printStartFailureOutput(ctx context.Context, plan deployPlan, steps deploySteps, status deployedStatus, view deployView) {
	reader, ok := steps.(startupLogReader)
	if !ok || status.Runtime == nil {
		return
	}
	for _, revision := range status.Runtime.Revisions {
		if revision.RevisionID != status.DesiredRevision || revision.StartFailed == nil {
			continue
		}
		log, err := reader.startupLog(ctx, plan.org, plan.name, revision.RevisionID)
		if err != nil || strings.TrimSpace(log.Tail) == "" {
			return
		}
		lines := strings.Split(strings.TrimRight(diagnostics.PlainText(diagnostics.Redact(log.Tail)), "\n"), "\n")
		if len(lines) > startFailureTailLines {
			lines = lines[len(lines)-startFailureTailLines:]
		}
		view.plain("Last output of the app before it failed (untrusted app output):")
		for _, line := range lines {
			view.plain("  | %s", line)
		}
		return
	}
}

// startFailureTailLines is how much of the app's own output a failed deploy prints.
const startFailureTailLines = 20

// statusReadIsFinal is a status refusal that retrying cannot fix: the session was signed out or
// lost access, or the app no longer exists. Unreachable APIs, 5xx and throttling are retried.
func statusReadIsFinal(err error) bool {
	var refused cliHTTPError
	if !errors.As(err, &refused) {
		return errors.Is(err, errNoOrganizationCredential)
	}
	switch refused.status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		return true
	}
	return false
}

func deployIsLive(status deployedStatus) bool {
	return status.DesiredRevision != "" && status.ActiveRevision == status.DesiredRevision && status.AvailableSlots > 0
}

func deployBlock(status deployedStatus) string {
	if status.Runtime == nil {
		return ""
	}
	for _, revision := range status.Runtime.Revisions {
		if revision.RevisionID == status.DesiredRevision && revision.Preparation == "failed" {
			return "its weights could not be prepared (" + preparationFailureText(revision.PreparationFailure) + ")"
		}
		if f := revision.StartFailed; revision.RevisionID == status.DesiredRevision && f != nil {
			return f.Message + " (" + strings.ReplaceAll(f.Phase, "_", " ") + ", " + f.Reason + "); " +
				"no new workers start for it and its workers are released. Fix the app and deploy again, " +
				"or deploy the same release again to retry"
		}
	}
	if status.Runtime.PlacementBlocked == nil {
		return ""
	}
	if block := status.Runtime.PlacementBlocked; block.Revision == "" || block.Revision == status.DesiredRevision {
		return block.Reason
	}
	return ""
}

// deployProgress names the desired revision's replica phases and its recent failures.
func deployProgress(status deployedStatus) []string {
	if status.Runtime == nil {
		if status.StartingReplicas > 0 {
			return []string{"starting"}
		}
		return nil
	}
	var lines []string
	for _, revision := range status.Runtime.Revisions {
		if revision.RevisionID != status.DesiredRevision {
			continue
		}
		switch revision.Preparation {
		case "pending", "expired":
			lines = append(lines, "preparing weights: queued")
		case "preparing":
			lines = append(lines, "preparing weights")
		case "retrying":
			lines = append(lines, "preparing weights: retrying after "+preparationFailureText(revision.PreparationFailure))
		}
	}
	lines = append(lines, machineProgress(status)...)
	for _, replica := range status.Runtime.Replicas {
		if replica.RevisionID != status.DesiredRevision {
			continue
		}
		phase := replica.Phase
		if replica.StartupPhase != "" {
			phase += ": " + replica.StartupPhase
		}
		lines = append(lines, phase)
	}
	for _, failure := range status.Runtime.RecentFailures {
		if failure.Revision == status.DesiredRevision {
			lines = append(lines, fmt.Sprintf("! %s failed: %s (%s)", failure.Phase, failure.Reason, failure.At.UTC().Format(time.RFC3339)))
		}
	}
	return lines
}

// machineProgress says what each machine of the desired revision is doing before its replica
// appears: booting, joining, or downloading weights.
func machineProgress(status deployedStatus) []string {
	replicas := 0
	for _, r := range status.Runtime.Replicas {
		if r.RevisionID == status.DesiredRevision {
			replicas++
		}
	}
	var lines []string
	for _, a := range status.Runtime.Allocations {
		if a.RevisionID != status.DesiredRevision {
			continue
		}
		switch w := a.Weights; {
		case a.Phase == "booting":
			lines = append(lines, "machine booting")
		case a.Phase != "running":
			lines = append(lines, "machine "+strings.ReplaceAll(a.Phase, "_", " "))
		case w != nil && w.DownloadedBytes < w.TotalBytes:
			lines = append(lines, fmt.Sprintf("downloading weights %s of %s GB (%d%%)",
				gigabytes(w.DownloadedBytes), gigabytes(w.TotalBytes), w.DownloadedBytes*100/w.TotalBytes))
		case replicas > 0:
		case w != nil:
			lines = append(lines, "weights downloaded, starting the app")
		default:
			lines = append(lines, "machine starting")
		}
	}
	return lines
}

func gigabytes(bytes int64) string {
	return strconv.FormatFloat(float64(bytes)/1e9, 'f', 1, 64)
}

var errDeployBlocked = errors.New("deploy did not go live")

func printDeployLive(view deployView, plan deployPlan, status deployedStatus) {
	view.plain("%s is live (revision %s, %d slot(s) ready)", plan.name, status.ActiveRevision, status.AvailableSlots)
	if status.SessionPath != "" {
		endpoint := status.SessionPath
		if gateway := strings.TrimRight(plan.gatewayOverride, "/"); gateway != "" {
			endpoint = gateway + status.SessionPath
		}
		view.plain("  Endpoint: %s", endpoint)
		view.line("")
		view.line("  " + view.mode.Paint(term.ToneDim, "Endpoint") + "  " + view.mode.Paint(term.ToneBlue, endpoint))
	}
	if plan.trace != nil {
		view.line("  " + view.mode.Paint(term.ToneDim, "Total") + "     " + view.mode.Paint(term.ToneText, term.Duration(time.Since(plan.trace.began))))
	}
	view.plain("Next:")
	view.plain("  sema-app app logs --follow     watch its output")
	view.plain("  sema-app session grant         get a one-use session grant for a client")
	view.line("")
	view.line(view.mode.Next(fmt.Sprintf("%-26s", "sema-app connect"), "try it once"))
	view.line(view.mode.Next(fmt.Sprintf("%-26s", "sema-app app logs --follow"), "watch its output"))
	view.line(view.mode.Next(fmt.Sprintf("%-26s", "sema-app session grant"), "a one-use session grant for a client"))
}

func revisionDetail(revision string) string {
	if revision == "" {
		return ""
	}
	return "revision " + revision
}

func liveDetail(status deployedStatus) string {
	slots := "slots"
	if status.AvailableSlots == 1 {
		slots = "slot"
	}
	return fmt.Sprintf("revision %s · %d %s ready", status.ActiveRevision, status.AvailableSlots, slots)
}

func say(out io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(out, format+"\n", args...)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	staged, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer func() { _ = os.Remove(staged.Name()) }()
	_, err = staged.Write(data)
	if closeErr := staged.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(staged.Name(), mode)
	}
	if err == nil {
		err = os.Rename(staged.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// runDeploy is `sema-app deploy`: build (when a registry is set), upload weights, deploy, and
// wait until the app is live, from inside a project directory.
func runDeploy(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app deploy", flag.ContinueOnError)
	flags.SetOutput(out)
	org := flags.String("org", "", "organization (default: the one chosen at sign-in)")
	registry := flags.String("registry", os.Getenv("SEMA_REGISTRY"), "your own registry HOST/NAMESPACE to publish to (default: SEMA_REGISTRY, else the platform registry)")
	noBuild := flags.Bool("no-build", false, "deploy the pinned image in app.json without building the Dockerfile")
	remoteBuild := flags.Bool("remote-build", false, "upload source and build on a disposable remote CPU worker; Docker is not required here")
	newBuild := flags.Bool("new-build", false, "with --remote-build, start another build after the saved operation has finished")
	weights := flags.String("weights", "", "directory holding the files app.json declares (default: ./weights)")
	timeout := flags.Duration("timeout", defaultDeployTimeout, "how long to wait for the app to go live; the deploy keeps running after it")
	reportPath := flags.String("report", "", "deployment timing report path (default: .sema/deployments/<attempt>.json)")
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		return usageError("usage: sema-app deploy [--registry HOST/NAMESPACE | --no-build] [--weights DIR] [--timeout 15m] [--org ORG_ID]")
	}
	if *noBuild && *registry != "" {
		return usageError("--no-build and --registry cannot be combined")
	}
	if (*remoteBuild && (*noBuild || *registry != "")) || (*newBuild && !*remoteBuild) {
		return usageError("--remote-build requires the platform registry and cannot use --no-build; --new-build requires --remote-build")
	}
	base := apiBase()
	if base == "" {
		return usageError("no API origin. Sign in once with sema-app auth login, or set SEMA_API_URL")
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	trace := newDeployTrace(dir, *reportPath, out)
	view := newDeployView(out)
	defer func() {
		trace.checkpoint()
		view.plain("Deployment timing report: %s", trace.path)
		view.line("  " + view.mode.Paint(term.ToneDim, "Timing report "+trace.path))
	}()
	done := trace.phase("validation")
	plan, err := loadDeployPlan(dir, deployOptions{
		org: orgFor(*org, base), registry: *registry, weights: *weights, noBuild: *noBuild,
		timeout: *timeout, poll: deployPollInterval,
	})
	done(err)
	if err != nil {
		trace.Outcome = "failed"
		return err
	}
	trace.Org, trace.App = plan.org, plan.name
	view.line(view.mode.Header("deploy", plan.name+" → "+plan.org))
	plan.trace = trace
	plan.gatewayOverride = os.Getenv("SEMA_GATEWAY_URL")
	if plan.gatewayOverride == "" && appauth.HTTPSOrigin(base) {
		// Hosted Semafore serves sessions on the API origin.
		plan.gatewayOverride = base
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *remoteBuild {
		err := runRemoteDeploy(ctx, plan, base, *newBuild, out)
		if err != nil {
			trace.Outcome = "failed"
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				trace.Outcome = "waiting"
			}
		} else {
			trace.Outcome = "ready"
		}
		return err
	}
	status, err := runDeployFlow(ctx, plan, cliDeploySteps{base: base, trace: trace, measured: &deployMeasured{}}, out)
	switch {
	case ctx.Err() != nil:
		trace.Outcome = "cancelled"
		if err == nil {
			err = errInterrupted
		}
	case err != nil:
		trace.Outcome = "failed"
	case deployIsLive(status):
		trace.Outcome = "ready"
	default:
		trace.Outcome = "waiting"
	}
	return err
}

// cliDeploySteps runs the existing image, artifact and organization API commands.
type cliDeploySteps struct {
	base     string
	trace    *deployTrace
	measured *deployMeasured
}

func (s cliDeploySteps) measures() *deployMeasured { return s.measured }

func (s cliDeploySteps) pushCredential(ctx context.Context, org, app string) (appregistry.Credential, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	client, token, err := organizationAPIClient(ctx, s.base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return appregistry.Credential{}, err
	}
	defer client.CloseIdleConnections()
	data, err := requestCLIAPI(ctx, client, http.MethodPost, s.base+"/v1/orgs/"+url.PathEscape(org)+"/apps/"+url.PathEscape(app)+"/registry-credentials", token, nil, "", true)
	var status cliHTTPError
	if errors.As(err, &status) && status.status == http.StatusNotFound {
		return appregistry.Credential{}, errors.New("this Semaphore has no platform registry")
	}
	if err != nil {
		return appregistry.Credential{}, err
	}
	var reply struct {
		Data appregistry.Credential `json:"data"`
	}
	if err := json.Unmarshal(data, &reply); err != nil || reply.Data.Registry == "" || reply.Data.Repository == "" || reply.Data.Password == "" {
		return appregistry.Credential{}, errors.New("the API returned an invalid push credential")
	}
	return reply.Data, nil
}

func (s cliDeploySteps) buildAndPublish(ctx context.Context, dir, tag string, credential *appregistry.Credential) (string, []byte, error) {
	done := s.trace.phase("image_build")
	buildLog := io.Writer(os.Stderr)
	var status func(string)
	if s.measured != nil {
		if s.measured.buildLog != nil {
			buildLog = s.measured.buildLog
		}
		status = s.measured.buildStatus
	}
	log := newBuildKitLog(buildLog, status)
	err := runImageBuildLog([]string{"--tag", tag, "--context", dir}, io.Discard, log)
	done(err)
	if s.measured != nil {
		s.measured.buildSteps, s.measured.buildCached = log.stats()
		s.measured.buildTail = log.lastLines()
	}
	if err != nil {
		return "", nil, err
	}
	if status != nil {
		status("Publishing " + tag)
	}
	done = s.trace.phase("image_publish")
	var publishErr error
	defer func() { done(publishErr) }()
	if credential != nil {
		image, proof, err := publishWithCredential(ctx, tag, *credential)
		publishErr = err
		return image, proof, err
	}
	staging, err := os.MkdirTemp(dir, ".sema-publish-")
	if err != nil {
		publishErr = err
		return "", nil, err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	proofPath := filepath.Join(staging, imageProofFile)
	var published bytes.Buffer
	if err := runImagePublish([]string{"--tag", tag, "--proof-out", proofPath}, &published); err != nil {
		publishErr = err
		return "", nil, err
	}
	var result struct {
		Image string `json:"image"`
	}
	if err := json.Unmarshal(published.Bytes(), &result); err != nil || result.Image == "" {
		publishErr = errors.New("image publish did not report the published digest")
		return "", nil, publishErr
	}
	proof, err := readImageProof(proofPath)
	publishErr = err
	return result.Image, proof, err
}

func (s cliDeploySteps) uploadArtifacts(_ context.Context, org, specPath, source string) (string, error) {
	var uploaded bytes.Buffer
	args := []string{"--org", org, "--spec", specPath, "--source", source}
	reportPath := ""
	if s.trace != nil {
		// The upload's own report (sizes, starting offsets, accepted bytes) sits beside the
		// deployment timing report, and its counts are what the screen shows.
		reportPath = strings.TrimSuffix(s.trace.path, ".json") + "-upload.json"
		args = append(args, "--report", reportPath)
	}
	err := runArtifact("upload", args, &uploaded)
	if reportPath != "" && s.measured != nil {
		s.measured.upload = readArtifactUploadReport(reportPath)
	}
	if err != nil {
		return "", err
	}
	var status struct {
		ID       string `json:"artifact_id"`
		Complete bool   `json:"complete"`
	}
	if err := json.Unmarshal(uploaded.Bytes(), &status); err != nil || status.ID == "" || !status.Complete {
		return "", errors.New("the weights upload did not complete; run sema-app deploy again to resume it")
	}
	return status.ID, nil
}

func (s cliDeploySteps) appRequest(ctx context.Context, method, org, app, query string, body any) (deployedStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	client, token, err := organizationAPIClient(ctx, s.base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return deployedStatus{}, err
	}
	defer client.CloseIdleConnections()
	data, err := requestCLIAPI(ctx, client, method, s.base+"/v1/orgs/"+url.PathEscape(org)+"/apps/"+url.PathEscape(app)+query, token, body, "", true)
	if err != nil {
		return deployedStatus{}, err
	}
	var reply struct {
		Data deployedStatus `json:"data"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return deployedStatus{}, errors.New("the API returned an invalid app status")
	}
	return reply.Data, nil
}

func (s cliDeploySteps) putApp(ctx context.Context, org, app string, spec, proof []byte, artifactID string) (deployedStatus, error) {
	payload := map[string]any{"spec": json.RawMessage(spec)}
	if len(proof) > 0 {
		payload["image_proof"] = json.RawMessage(proof)
	}
	if artifactID != "" {
		payload["artifact_id"] = artifactID
	}
	status, err := s.appRequest(ctx, http.MethodPut, org, app, "", payload)
	var refused cliHTTPError
	// stage_required names this refusal; a server too old to send codes sends a bare 409.
	if errors.As(err, &refused) && (refused.code == "stage_required" || (refused.code == "" && refused.status == http.StatusConflict)) {
		// The API takes a changed release for a running app only as a staged deployment;
		// runDeployFlow stages and promotes it (deploy_staged.go).
		return status, fmt.Errorf("%w: %w", errStageRequired, err)
	}
	return status, err
}

func (s cliDeploySteps) startupLog(ctx context.Context, org, app, revision string) (appdir.StartupFailureLog, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client, token, err := organizationAPIClient(ctx, s.base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return appdir.StartupFailureLog{}, err
	}
	defer client.CloseIdleConnections()
	data, err := requestCLIAPI(ctx, client, http.MethodGet, s.base+"/v1/orgs/"+url.PathEscape(org)+"/apps/"+url.PathEscape(app)+
		"/revisions/"+url.PathEscape(revision)+"/startup-log", token, nil, "", true)
	if err != nil {
		return appdir.StartupFailureLog{}, err
	}
	var reply struct {
		Data appdir.StartupFailureLog `json:"data"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return appdir.StartupFailureLog{}, errors.New("the API returned an invalid startup log")
	}
	return reply.Data, nil
}

func (s cliDeploySteps) appStatus(ctx context.Context, org, app string) (deployedStatus, error) {
	return s.appRequest(ctx, http.MethodGet, org, app, "?view=runtime", nil)
}

// publishWithCredential pushes the built tag with an in-memory platform-registry credential and
// collects its image proof from the same registry. Nothing is written to the Docker
// configuration, so the credential ends with this process (ADR-118).
func publishWithCredential(ctx context.Context, tagText string, credential appregistry.Credential) (string, []byte, error) {
	tag, err := parseImageTag(tagText)
	if err != nil {
		return "", nil, err
	}
	auth := authn.FromConfig(authn.AuthConfig{Username: credential.Username, Password: credential.Password})
	base, err := newRegistryHTTPTransport("")
	if err != nil {
		return "", nil, err
	}
	defer base.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	imageID, err := inspectImageForPublish(ctx, tag)
	if err != nil {
		return "", nil, err
	}
	ref, configDigest, err := pushLocalImage(ctx, tag, imageID, base, auth)
	if err != nil {
		return "", nil, err
	}
	probe, finish := context.WithTimeout(ctx, 2*time.Minute)
	defer finish()
	proof, image, err := collectImageDocuments(probe, ref, auth, base)
	if err != nil {
		return "", nil, fmt.Errorf("verify %s: %w", ref.Name(), err)
	}
	if image.ConfigDigest != configDigest {
		return "", nil, fmt.Errorf("pushed manifest %s does not describe the built image", ref.Name())
	}
	raw, err := json.Marshal(proof)
	if err != nil {
		return "", nil, err
	}
	return ref.Name(), raw, nil
}

// preparationFailureText names a weight preparation failure for the customer.
func preparationFailureText(reason string) string {
	switch reason {
	case "preparation_input":
		return "the weights are larger than the platform prepares, or the spec is not eligible"
	case "preparation_digest":
		return "a weight file did not match its checksum"
	case "preparation_space":
		return "not enough preparation disk space"
	case "preparation_download", "preparation_grants":
		return "the weights could not be read from storage"
	case "":
		return "unknown reason"
	}
	return strings.TrimPrefix(reason, "preparation_")
}
