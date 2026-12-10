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
	"strings"
	"syscall"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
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
	trace           *deployTrace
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
			raw = append(pinned, '\n')
			plan.raw, plan.pinnedWeights = raw, len(files)
		}
	}
	if !plan.build {
		if _, err := appspec.Parse(raw); err != nil {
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
	if plan.pinnedWeights > 0 {
		if err := writeFileAtomic(plan.specPath, plan.raw, 0o644); err != nil {
			return deployedStatus{}, err
		}
		say(out, "Pinned %d weight files in app.json", plan.pinnedWeights)
	}
	raw, proof, err := prepareDeployImage(ctx, &plan, steps, out)
	if err != nil {
		return deployedStatus{}, err
	}
	artifactID := ""
	if plan.publicImport != nil {
		say(out, "Importing pinned public artifacts")
		done := plan.trace.phase("artifact_import")
		artifactID, err = steps.importArtifacts(ctx, plan.org, plan.name, *plan.publicImport)
		done(err)
		if err != nil {
			return deployedStatus{}, fmt.Errorf("import weights: %w", err)
		}
	} else if plan.hasArtifacts {
		say(out, "Uploading weights from %s (files already uploaded are reused)", plan.weights)
		done := plan.trace.phase("artifact_upload")
		artifactID, err = steps.uploadArtifacts(ctx, plan.org, plan.specPath, plan.weights)
		done(err)
		if err != nil {
			return deployedStatus{}, fmt.Errorf("upload weights: %w", err)
		}
	}
	if plan.trace != nil {
		plan.trace.Artifact = artifactID
	}
	say(out, "Deploying %s to %s", plan.name, plan.org)
	done := plan.trace.phase("api_deploy")
	status, err := steps.putApp(ctx, plan.org, plan.name, raw, proof, artifactID)
	done(err)
	plan.trace.status(status)
	if err != nil {
		return deployedStatus{}, fmt.Errorf("deploy %s: %w", plan.name, err)
	}
	done = plan.trace.phase("wait_for_ready")
	status, err = waitForDeploy(ctx, plan, steps, status, out)
	done(err)
	plan.trace.status(status)
	if plan.trace != nil && err == nil && deployIsLive(status) {
		elapsed := time.Since(plan.trace.began).Seconds()
		plan.trace.ReadySeconds = &elapsed
	}
	return status, err
}

// prepareDeployImage builds and publishes the Dockerfile when a registry is set, pinning the
// published digest into app.json (like a lockfile). Otherwise it deploys app.json's pinned image.
func prepareDeployImage(ctx context.Context, plan *deployPlan, steps deploySteps, out io.Writer) ([]byte, []byte, error) {
	proofPath := filepath.Join(plan.dir, imageProofFile)
	if !plan.build {
		if plan.dockerfile {
			say(out, "Using the pinned image in app.json (--no-build).")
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
	say(out, "Building and publishing %s", tag)
	done := plan.trace.phase("image_prepare")
	image, proof, err := steps.buildAndPublish(ctx, plan.dir, tag, credential)
	done(err)
	if err != nil {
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
	say(out, "Pinned %s in app.json", image)
	plan.raw = pinned
	return pinned, proof, nil
}

func readOptionalImageProof(path string) ([]byte, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return readImageProof(path)
}

// waitForDeploy polls until the desired revision is active with a free slot. It prints each new
// phase and failure once. An interrupt or timeout leaves the deployment running.
func waitForDeploy(ctx context.Context, plan deployPlan, steps deploySteps, status deployedStatus, out io.Writer) (deployedStatus, error) {
	deadline := time.NewTimer(plan.timeout)
	defer deadline.Stop()
	seen := map[string]bool{}
	for {
		next, err := steps.appStatus(ctx, plan.org, plan.name)
		if ctx.Err() != nil {
			say(out, "Stopped waiting. The deployment continues; check it with: sema-app app status")
			return status, nil
		}
		if err != nil {
			say(out, "  (status read failed, retrying: %v)", err)
		} else {
			status = next
			if deployIsLive(status) {
				printDeployLive(out, plan, status)
				return status, nil
			}
			if block := deployBlock(status); block != "" {
				return status, fmt.Errorf("%s cannot start: %s", plan.name, block)
			}
			for _, line := range deployProgress(status) {
				if !seen[line] {
					seen[line] = true
					say(out, "  %s", line)
				}
			}
		}
		select {
		case <-ctx.Done():
			say(out, "Stopped waiting. The deployment continues; check it with: sema-app app status")
			return status, nil
		case <-deadline.C:
			return status, fmt.Errorf("%s is still running after %s and is not live yet; check it with: sema-app app status (or sema-app app logs --follow)", plan.name, plan.timeout)
		case <-time.After(plan.poll):
		}
	}
}

func deployIsLive(status deployedStatus) bool {
	return status.DesiredRevision != "" && status.ActiveRevision == status.DesiredRevision && status.AvailableSlots > 0
}

func deployBlock(status deployedStatus) string {
	if status.Runtime == nil || status.Runtime.PlacementBlocked == nil {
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

func printDeployLive(out io.Writer, plan deployPlan, status deployedStatus) {
	say(out, "%s is live (revision %s, %d slot(s) ready)", plan.name, status.ActiveRevision, status.AvailableSlots)
	if status.SessionPath != "" {
		endpoint := status.SessionPath
		if gateway := strings.TrimRight(plan.gatewayOverride, "/"); gateway != "" {
			endpoint = gateway + status.SessionPath
		}
		say(out, "  Sessions: %s", endpoint)
	}
	say(out, "Next:")
	say(out, "  sema-app app logs --follow     watch its output")
	say(out, "  sema-app session grant         get a one-use session grant for a client")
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
	defer func() { trace.checkpoint(); say(out, "Deployment timing report: %s", trace.path) }()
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
	plan.trace = trace
	plan.gatewayOverride = os.Getenv("SEMA_GATEWAY_URL")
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
	status, err := runDeployFlow(ctx, plan, cliDeploySteps{base: base, trace: trace}, out)
	switch {
	case ctx.Err() != nil:
		trace.Outcome = "cancelled"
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
	base  string
	trace *deployTrace
}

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
	err := runImageBuild([]string{"--tag", tag, "--context", dir}, io.Discard)
	done(err)
	if err != nil {
		return "", nil, err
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
	if err := runArtifact("upload", []string{"--org", org, "--spec", specPath, "--source", source}, &uploaded); err != nil {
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
	return s.appRequest(ctx, http.MethodPut, org, app, "", payload)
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
