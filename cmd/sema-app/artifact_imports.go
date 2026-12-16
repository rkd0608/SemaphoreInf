package main

import (
	"bytes"
	"context"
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
	"regexp"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

const artifactSourceFile = "artifact-source.json"
const importWaitLimit = 2 * time.Hour

var fullHubCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
var hubRepository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}/[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)
var importJobID = regexp.MustCompile(`^imp_[0-9a-f]{64}$`)

type artifactSource struct {
	SourceRevision string            `json:"source_revision,omitempty"`
	Sources        map[string]string `json:"sources,omitempty"`
	HuggingFace    *struct {
		Repository string `json:"repository"`
		Revision   string `json:"revision"`
	} `json:"huggingface,omitempty"`
}

// resolveArtifactSource does no networking and never guesses checksums. Its only
// Hub-specific behavior is composing file URLs at an already-pinned full commit.
func resolveArtifactSource(path string, manifest appspec.ArtifactManifest) (appdir.ArtifactImportRequest, error) {
	var request appdir.ArtifactImportRequest
	input, err := os.Open(path)
	if err != nil {
		return request, err
	}
	defer input.Close()
	raw, err := io.ReadAll(io.LimitReader(input, (256<<10)+1))
	if err != nil || len(raw) > 256<<10 {
		return request, errors.New("artifact source file must be at most 256 KiB")
	}
	var source artifactSource
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&source) != nil || decoder.Decode(new(any)) != io.EOF {
		return request, errors.New("invalid artifact source file")
	}
	request = appdir.ArtifactImportRequest{Manifest: manifest.Canonical(), Sources: source.Sources, SourceRevision: source.SourceRevision}
	if hub := source.HuggingFace; hub != nil {
		if source.SourceRevision != "" || source.Sources != nil || !hubRepository.MatchString(hub.Repository) || !fullHubCommit.MatchString(hub.Revision) {
			return request, errors.New("Hugging Face source needs owner/repository and a full lowercase commit hash; explicit sources cannot be combined with it")
		}
		request.SourceRevision = "hf:" + hub.Repository + "@" + hub.Revision
		request.Sources = map[string]string{}
		for _, file := range manifest.Files {
			request.Sources[file.Path] = "https://huggingface.co/" + hub.Repository + "/resolve/" + hub.Revision + "/" + file.Path
		}
	}
	if request.Validate() != nil {
		return appdir.ArtifactImportRequest{}, errors.New("artifact source must name pinned public HTTPS files matching app.json's size and SHA-256 manifest")
	}
	return request, nil
}

func runArtifactImport(action string, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app artifact "+action, flag.ContinueOnError)
	asJSON := jsonOutputFlag(flags)
	org := flags.String("org", "", "organization (default: chosen organization)")
	app := flags.String("app", "", "app (default: current project)")
	job := flags.String("job", "", "import job ID")
	var specPath, source string
	wait := importWaitLimit
	if action == "import" {
		flags.StringVar(&specPath, "spec", "", "app spec (default: app.json)")
		flags.StringVar(&source, "source", "", "public source description (default: artifact-source.json)")
		flags.DurationVar(&wait, "wait", importWaitLimit, "maximum time to wait; timeout leaves the durable job running")
	}
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 || wait <= 0 {
		return usageError("unexpected import arguments or invalid wait duration")
	}
	base := apiBase()
	*org = orgFor(*org, base)
	if project, found, err := workingProject(); err != nil {
		return err
	} else if found {
		if *app == "" {
			*app = project.name
		}
		if specPath == "" {
			specPath = project.path
		}
	}
	var request appdir.ArtifactImportRequest
	if action == "import" {
		if *job != "" {
			return usageError("artifact import creates or resumes a matching request; use import-status --job for an existing job")
		}
		if specPath == "" {
			specPath = projectSpecFile
		}
		if source == "" {
			source = filepath.Join(filepath.Dir(specPath), artifactSourceFile)
		}
		spec, err := appspec.Load(specPath)
		if err != nil {
			return err
		}
		if *app != "" && *app != spec.Name {
			return usageError("--app differs from the app spec")
		}
		*app = spec.Name
		if spec.Artifacts == nil {
			return usageError("app spec must contain a pinned artifact manifest")
		}
		request, err = resolveArtifactSource(source, *spec.Artifacts)
		if err != nil {
			return err
		}
	} else if !importJobID.MatchString(*job) {
		return usageError("--job must be an import job ID")
	}
	if *org == "" || !appspec.ValidName(*app) {
		return usageError("choose an organization and app, or run from a project")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, token, err := organizationAPIClient(ctx, base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	client.Timeout = 0
	api := artifactImportAPI(client, base, token, *org, *app)
	var status appdir.ArtifactImport
	view := newImportView(out, *asJSON, *app, request)
	if action == "import" {
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		status, err = api.startAndWaitImport(ctx, *org, *app, request, 2*time.Second, func(job appdir.ArtifactImport) {
			if view != nil {
				view.started(job)
				return
			}
			say(os.Stderr, "Artifact import: %s (use artifact import-status --job %s to inspect it)", job.ID, job.ID)
		}, view.update)
		if view != nil {
			return view.finish(status, err)
		}
	} else {
		method := http.MethodGet
		if action == "import-cancel" {
			method = http.MethodDelete
		}
		err = api.request(ctx, method, "/"+*job, nil, -1, &status)
		if err == nil {
			err = validateImportStatus(status, *org, *app, *job)
		}
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(status)
}
func artifactImportAPI(client *http.Client, base, token, org, app string) artifactClient {
	return artifactClient{http: client, base: base + "/v1/orgs/" + url.PathEscape(org) + "/apps/" + url.PathEscape(app) + "/artifact-imports", token: token}
}
func validateImportStatus(job appdir.ArtifactImport, org, app, id string) error {
	if !importJobID.MatchString(job.ID) || job.ID != id || job.Organization != org || job.App != app {
		return errors.New("artifact import API returned a different job scope")
	}
	switch job.State {
	case "queued", "running", "cancelling", "cancelled", "failed", "succeeded":
		return nil
	default:
		return errors.New("artifact import API returned an unknown state")
	}
}
func (api artifactClient) startAndWaitImport(ctx context.Context, org, app string, request appdir.ArtifactImportRequest, poll time.Duration, onStart func(appdir.ArtifactImport), onPoll ...func(appdir.ArtifactImport)) (appdir.ArtifactImport, error) {
	var job appdir.ArtifactImport
	if request.Validate() != nil || poll <= 0 {
		return job, errors.New("invalid artifact import request or polling interval")
	}
	body, err := json.Marshal(request)
	if err != nil {
		return job, err
	}
	if err = api.request(ctx, http.MethodPost, "", body, -1, &job); err != nil {
		var response cliHTTPError
		if errors.As(err, &response) && response.status == http.StatusNotFound {
			return job, errors.New("public imports are not enabled on this Semaphore; use local weights or ask the operator to enable public sources")
		}
		return job, err
	}
	id := job.ID
	expected, _ := request.Manifest.Digest()
	if err := validateImportStatus(job, org, app, id); err != nil {
		return job, err
	}
	if onStart != nil {
		onStart(job)
	}
	for {
		if err := validateImportStatus(job, org, app, id); err != nil {
			return job, err
		}
		switch job.State {
		case "succeeded":
			if job.ArtifactID != expected {
				return job, errors.New("artifact import returned a different manifest")
			}
			return job, nil
		case "failed", "cancelled":
			return job, fmt.Errorf("artifact import %s %s; inspect it with artifact import-status --job %s", id, job.State, id)
		}
		select {
		case <-ctx.Done():
			return job, fmt.Errorf("stopped waiting for artifact import %s; this does not cancel the job; inspect it with artifact import-status --job %s: %w", id, id, ctx.Err())
		case <-time.After(poll):
		}
		if err := api.request(ctx, http.MethodGet, "/"+id, nil, -1, &job); err != nil {
			return job, err
		}
		for _, update := range onPoll {
			update(job)
		}
	}
}
func (s cliDeploySteps) importArtifacts(ctx context.Context, org, app string, request appdir.ArtifactImportRequest) (string, error) {
	client, token, err := organizationAPIClient(ctx, s.base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return "", err
	}
	defer client.CloseIdleConnections()
	client.Timeout = 0
	ctx, cancel := context.WithTimeout(ctx, importWaitLimit)
	defer cancel()
	job, err := artifactImportAPI(client, s.base, token, org, app).startAndWaitImport(ctx, org, app, request, 2*time.Second, func(job appdir.ArtifactImport) {
		if s.trace != nil {
			s.trace.ImportJob = job.ID
			s.trace.checkpoint()
		}
		say(os.Stderr, "Artifact import: %s", job.ID)
	})
	return job.ArtifactID, err
}
