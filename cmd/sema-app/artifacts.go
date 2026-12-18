package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appauth"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func runArtifact(action string, args []string, out io.Writer) (resultErr error) {
	if action == "import" || action == "import-status" || action == "import-cancel" {
		return runArtifactImport(action, args, out)
	}
	flags := flag.NewFlagSet("sema-app artifact "+action, flag.ContinueOnError)
	asJSON := jsonOutputFlag(flags)
	org := flags.String("org", "", "organization ID")
	var specPath, source, app, id, reportPath string
	var restart bool
	if action == "upload" {
		flags.StringVar(&specPath, "spec", "", "app spec containing the exact artifact manifest")
		flags.StringVar(&source, "source", "", "directory containing the declared files")
		flags.BoolVar(&restart, "restart", false, "resend all hosted chunks after correcting an integrity failure")
		flags.StringVar(&reportPath, "report", "", "save upload payload counts and committed starting offsets, including on failure")
	} else {
		flags.StringVar(&app, "app", "", "app name")
		flags.StringVar(&id, "artifact", "", "artifact ID")
	}
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	base := apiBase()
	*org = orgFor(*org, base)
	if project, found, err := workingProject(); err != nil {
		return err
	} else if found {
		if action == "upload" && specPath == "" {
			specPath = project.path
		}
		if action != "upload" && app == "" {
			app = project.name
		}
	}
	if flags.NArg() != 0 || *org == "" {
		return usageError("--org is required (or choose one with sema-app org use) and positional arguments are unsupported")
	}
	var spec appspec.Spec
	if action == "upload" {
		if source == "" || specPath == "" {
			return usageError("artifact upload requires --spec and --source")
		}
		var err error
		spec, err = loadAppSpec(specPath)
		if err != nil {
			return err
		}
		if spec.Artifacts == nil {
			return usageError("artifact upload requires an artifact manifest in the app spec")
		}
		app = spec.Name
	} else if !appspec.ValidName(app) || id == "" {
		return usageError("artifact status requires --app and --artifact")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var report *artifactUploadReport
	if action == "upload" {
		artifactID, err := spec.Artifacts.Digest()
		if err != nil {
			return err
		}
		report, err = newArtifactUploadReport(reportPath, *org, app, artifactID, restart)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, report.finish(resultErr)) }()
	}
	client, token, err := organizationAPIClient(ctx, base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	// Each operation has its own deadline, including full-bundle completion.
	client.Timeout = 0
	api := artifactClient{client, base + "/v1/orgs/" + url.PathEscape(*org) + "/apps/" + url.PathEscape(app) + "/artifacts", token}
	m := writerMode(out)
	if *asJSON {
		m = term.Plain
	}
	var status appartifact.UploadStatus
	started := time.Now()
	if action == "upload" {
		var spin *term.Spinner
		if m.Interactive {
			_ = term.Println(out, m.Header("artifact upload", app+m.Text(" · "+source))+"\n")
			spin = m.Spin(out, fmt.Sprintf("Uploading %s", plural(len(spec.Artifacts.Files), "file")))
		}
		status, err = api.upload(ctx, *spec.Artifacts, source, restart, report)
		if spin != nil {
			spin.Stop("")
		}
	} else {
		err = api.request(ctx, http.MethodGet, "/"+url.PathEscape(id), nil, -1, &status)
	}
	if err != nil {
		return err
	}
	if m.Interactive {
		elapsed := time.Duration(0)
		if action == "upload" {
			elapsed = time.Since(started)
		}
		_, err := fmt.Fprintln(out, strings.Join(uploadStatusLines(m, status, elapsed), "\n"))
		return err
	}
	return json.NewEncoder(out).Encode(status)
}

type artifactClient struct {
	http  *http.Client
	base  string
	token string
}

func (api artifactClient) request(ctx context.Context, method, path string, body []byte, offset int64, result any) error {
	timeout := time.Minute
	if strings.HasSuffix(path, "/complete") {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, api.base+path, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid artifact API URL")
	}
	req.Header.Set("Authorization", "Bearer "+api.token)
	if offset >= 0 {
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := api.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("artifact API request failed; rerun upload to resume")
	}
	defer func() { _ = resp.Body.Close() }()
	if result == nil && resp.StatusCode == http.StatusNoContent {
		return nil
	}
	const maxReply = 256 << 10
	limit := int64(maxReply)
	if path == "/input" || path == "/artifacts" {
		limit = appartifact.ArtifactGrantJSONLimit
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var envelope struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
		Code  string          `json:"code"`
	}
	acceptedImport := resp.StatusCode == http.StatusAccepted && method == http.MethodPost && path == "" && strings.HasSuffix(api.base, "/artifact-imports")
	if resp.StatusCode != http.StatusOK && !acceptedImport {
		failure := cliHTTPError{api: "artifact API", status: resp.StatusCode, requestID: responseRequestID(resp)}
		if resp.StatusCode != http.StatusConflict && len(raw) <= maxReply && json.Unmarshal(raw, &envelope) == nil && apiErrorCode.MatchString(envelope.Code) {
			failure.code = envelope.Code
		}
		if resp.StatusCode == http.StatusConflict && len(raw) <= maxReply && json.Unmarshal(raw, &envelope) == nil {
			for _, known := range []error{appartifact.ErrUploadIntegrity, appartifact.ErrObjectUploadIntegrity} {
				if envelope.Error == known.Error() {
					return fmt.Errorf("%w: %s", failure, known)
				}
			}
		}
		return failure
	}
	if err != nil || int64(len(raw)) > limit || json.Unmarshal(raw, &envelope) != nil {
		return fmt.Errorf("invalid artifact API response (HTTP %d)", resp.StatusCode)
	}
	if !envelope.OK {
		return errors.New("artifact API did not confirm the request")
	}
	if result != nil && json.Unmarshal(envelope.Data, result) != nil {
		return errors.New("invalid artifact API response data")
	}
	return nil
}

func (api artifactClient) upload(ctx context.Context, manifest appspec.ArtifactManifest, source string, restart bool, reports ...*artifactUploadReport) (appartifact.UploadStatus, error) {
	var report *artifactUploadReport
	if len(reports) > 0 {
		report = reports[0]
	}
	var status appartifact.UploadStatus
	root, err := os.OpenRoot(source)
	if err != nil {
		return status, err
	}
	defer func() { _ = root.Close() }()
	raw, err := json.Marshal(manifest)
	if err != nil {
		return status, err
	}
	if err := api.request(ctx, http.MethodPost, "", raw, -1, &status); err != nil {
		return status, err
	}
	id, err := manifest.Digest()
	if err != nil || status.ID != id || len(status.Files) != len(manifest.Files) {
		return status, errors.New("artifact API returned a different manifest")
	}
	files := make(map[string]appspec.ArtifactFile, len(manifest.Files))
	for _, file := range manifest.Files {
		files[file.Path] = file
	}
	for i, entry := range status.Files {
		if file, ok := files[entry.Path]; !ok || file != entry.ArtifactFile || entry.Offset < 0 ||
			entry.Offset > entry.Size || (i > 0 && status.Files[i-1].Path >= entry.Path) {
			return status, errors.New("artifact API returned invalid upload progress")
		}
	}
	if report != nil {
		report.InitialComplete, report.InitialFiles = status.Complete, append([]appartifact.UploadFile{}, status.Files...)
		if err := report.save(); err != nil {
			return status, err
		}
	}
	if status.Complete {
		if report != nil {
			report.Complete = true
		}
		return status, nil
	}
	chunkBytes := appartifact.ChunkBytes
	if status.ChunkBytes != 0 {
		if status.ChunkBytes != appartifact.ObjectChunkBytes {
			return status, errors.New("unsupported object upload chunk size")
		}
		chunkBytes = status.ChunkBytes
	} else if restart {
		return status, errors.New("--restart is available for hosted object uploads")
	}
	buffer := make([]byte, chunkBytes)
	var objectClient *http.Client
	if status.ChunkBytes != 0 {
		transport := &http.Transport{ResponseHeaderTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second}
		defer transport.CloseIdleConnections()
		objectClient = &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	for i, entry := range status.Files {
		if restart {
			entry.Offset = 0
		}
		if entry.Size > 0 && entry.Offset == entry.Size {
			continue
		}
		path := "/" + id + "/files/" + strconv.Itoa(i)
		if err := api.uploadFile(ctx, root, path, entry, buffer, objectClient, report); err != nil {
			return status, fmt.Errorf("upload %s: %w", entry.Path, err)
		}
	}
	err = api.request(ctx, http.MethodPost, "/"+id+"/complete", nil, -1, &status)
	if err == nil && (!status.Complete || status.ID != id) {
		err = errors.New("artifact API did not confirm the verified bundle")
	}
	if report != nil {
		report.Complete = err == nil && status.Complete
	}
	return status, err
}

func (api artifactClient) uploadFile(ctx context.Context, root *os.Root, path string, entry appartifact.UploadFile, buffer []byte, objectClient *http.Client, report *artifactUploadReport) error {
	for dir := filepath.Dir(entry.Path); dir != "."; dir = filepath.Dir(dir) {
		if info, err := root.Lstat(dir); err != nil || !info.IsDir() {
			return errors.New("artifact parent must be a real directory")
		}
	}
	file, err := root.OpenFile(entry.Path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != entry.Size {
		return errors.New("artifact must be a regular file with the declared size")
	}
	if _, err := file.Seek(entry.Offset, io.SeekStart); err != nil {
		return err
	}
	if entry.Size == 0 {
		return api.putChunk(ctx, path, nil, 0, objectClient, report)
	}
	for offset := entry.Offset; offset < entry.Size; {
		chunk := buffer[:min(int64(len(buffer)), entry.Size-offset)]
		if _, err := io.ReadFull(file, chunk); err != nil {
			return err
		}
		if err := api.putChunk(ctx, path, chunk, offset, objectClient, report); err != nil {
			return err
		}
		offset += int64(len(chunk))
	}
	return nil
}

func (api artifactClient) putChunk(ctx context.Context, path string, chunk []byte, offset int64, objectClient *http.Client, report *artifactUploadReport) error {
	if objectClient == nil {
		return report.put(len(chunk), func() error { return api.request(ctx, http.MethodPut, path, chunk, offset, nil) })
	}
	digest := sha256.Sum256(chunk)
	checksum := base64.StdEncoding.EncodeToString(digest[:])
	body, err := json.Marshal(struct {
		Offset   int64  `json:"offset"`
		Checksum string `json:"checksum_sha256"`
	}{offset, checksum})
	if err != nil {
		return err
	}
	var grant appartifact.UploadGrant
	if err := api.request(ctx, http.MethodPost, path+"/grant", body, -1, &grant); err != nil {
		return err
	}
	u, err := url.Parse(grant.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback())) ||
		u.Query().Get("X-Amz-Signature") == "" {
		return errors.New("invalid artifact upload grant")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, grant.URL, bytes.NewReader(chunk))
	if err != nil {
		return errors.New("invalid object upload request")
	}
	req.Header = grant.Headers.Clone()
	return report.put(len(chunk), func() error {
		resp, err := objectClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("object upload failed; rerun upload to resume")
		}
		defer func() { _ = resp.Body.Close() }()
		// A conditional replay may already exist; completion independently verifies
		// its exact bytes before publishing anything.
		if resp.StatusCode == http.StatusPreconditionFailed && grant.Headers.Get("If-None-Match") == "*" {
			return nil
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("object upload returned HTTP %d", resp.StatusCode)
		}
		return nil
	})
}

func prepareArtifacts(args []string) error {
	flags := flag.NewFlagSet("sema-app prepare-artifacts", flag.ContinueOnError)
	path := flags.String("spec", "", "app spec with the artifact manifest")
	org := flags.String("org", "", "organization ID that owns the bundle")
	source := flags.String("source", "", "directory containing the declared input files")
	grantsStdin := flags.Bool("object-grants-stdin", false, "read short-lived object download grants from stdin")
	job := flags.String("job", "", "enrolled CPU artifact preparation job ID")
	allocation := flags.String("allocation", "", "enrolled worker allocation ID")
	root := flags.String("artifact-root", "", "existing private operator store")
	scratch := flags.String("preparation-scratch", "", "existing private scratch root; --job only, serialized and removed after verification")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *scratch != "" && (*job == "" || *allocation != "" || *root != "" || *path != "" || *org != "" || *source != "" || *grantsStdin) {
		return errors.New("--preparation-scratch requires --job and replaces --artifact-root")
	}
	if *scratch != "" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var digest string
		err := appartifact.WithPreparationScratch(ctx, *scratch, func(store *appartifact.LocalStore) (err error) {
			digest, err = prepareArtifactJob(ctx, store, *job)
			return err
		})
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"artifact_manifest_sha256": digest})
	}
	if *job != "" || *allocation != "" {
		if *path != "" || *org != "" || *source != "" || *grantsStdin {
			return errors.New("--job and --allocation load the exact spec and grants from the API")
		}
		if *job != "" && *allocation != "" {
			return errors.New("choose either --job or --allocation")
		}
		store, err := appartifact.OpenLocal(*root)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var digest string
		if *job != "" {
			digest, err = prepareArtifactJob(ctx, store, *job)
		} else {
			digest, err = prepareWorkerArtifact(ctx, store, *allocation, os.Getenv("SEMA_WORKER_ARTIFACT_TOKEN"), nil)
		}
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"artifact_manifest_sha256": digest})
	}
	if *grantsStdin == (*source != "") {
		return errors.New("prepare-artifacts requires exactly one of --source or --object-grants-stdin")
	}
	spec, err := appspec.Load(*path)
	if err != nil {
		return err
	}
	if !*grantsStdin && (spec.GPU.Count != 0 || spec.Protocol != "websocket" || spec.Scaling.MinWarm > 1) {
		return errors.New("prepare-artifacts requires a local CPU rollout spec")
	}
	store, err := appartifact.OpenLocal(*root)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var digest string
	if *grantsStdin {
		grants, readErr := readObjectGrants(os.Stdin)
		if readErr != nil {
			return readErr
		}
		digest, err = store.PrepareFromObjects(ctx, *org, spec, grants)
	} else {
		digest, err = store.Prepare(ctx, *org, spec, *source)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]string{"artifact_manifest_sha256": digest})
}

func prepareArtifactJob(ctx context.Context, store *appartifact.LocalStore, id string) (string, error) {
	token := os.Getenv("SEMA_ARTIFACT_JOB_TOKEN")
	if token == "" {
		return "", errors.New("SEMA_ARTIFACT_JOB_TOKEN is required")
	}
	api, err := artifactPreparationClient("/v1/artifact-preparation/jobs/"+url.PathEscape(id), token)
	if err != nil {
		return "", err
	}
	defer api.http.CloseIdleConnections()
	var input appapi.ArtifactPreparationInput
	if err := api.request(ctx, http.MethodPost, "/input", nil, -1, &input); err != nil {
		return "", err
	}
	if input.Job.ID != id {
		return "", errors.New("invalid artifact preparation input")
	}
	spec, err := appspec.Parse(input.Spec)
	if err != nil || spec.Artifacts == nil {
		return "", errors.New("invalid artifact preparation manifest")
	}
	if err := store.CheckPreparationSpace(*spec.Artifacts); err != nil {
		return "", err
	}
	expected := appdir.ArtifactPreparationResult{SpecSHA256: input.Job.SpecSHA256, ArtifactSHA256: input.Job.ArtifactSHA256}
	// Re-fetching the input re-signs the grants for the same job; the identity must not move.
	refetch := func(ctx context.Context) ([]appartifact.ObjectGrant, error) {
		var again appapi.ArtifactPreparationInput
		if err := api.request(ctx, http.MethodPost, "/input", nil, -1, &again); err != nil {
			return nil, err
		}
		if again.Job.ID != id || again.Job.SpecSHA256 != expected.SpecSHA256 || again.Job.ArtifactSHA256 != expected.ArtifactSHA256 {
			return nil, errors.New("artifact preparation input changed while renewing grants")
		}
		return again.Grants, nil
	}
	return api.materialize(ctx, store, input.Job.Organization, input.Job.App, input.Spec, renewingGrants(input.Grants, refetch), expected, input.Job.ExpiresAt, "/complete")
}

// renewingGrants is a grant source that starts with the grants in hand and re-fetches after.
func renewingGrants(first []appartifact.ObjectGrant, refetch appartifact.GrantSource) appartifact.GrantSource {
	var used atomic.Bool
	return func(ctx context.Context) ([]appartifact.ObjectGrant, error) {
		if used.CompareAndSwap(false, true) {
			return first, nil
		}
		return refetch(ctx)
	}
}

// startImage, when set, is given the revision's verified image as soon as the worker knows it,
// so its pull can run beside the weight download (ADR-150).
type startImage func(image *appspec.ResolvedImage, source string)

func prepareWorkerArtifact(ctx context.Context, store *appartifact.LocalStore, id, token string, start startImage) (string, error) {
	if token == "" {
		return "", errors.New("SEMA_WORKER_ARTIFACT_TOKEN is required")
	}
	api, err := artifactPreparationClient("/v1/worker-enrollment/"+url.PathEscape(id), token)
	if err != nil {
		return "", err
	}
	defer api.http.CloseIdleConnections()
	return prepareWorkerArtifactFrom(ctx, store, id, api, start)
}

func prepareWorkerArtifactFrom(ctx context.Context, store *appartifact.LocalStore, id string, api artifactClient, start startImage) (string, error) {
	var input appapi.WorkerArtifactDelivery
	if err := api.request(ctx, http.MethodPost, "/artifacts", nil, -1, &input); err != nil {
		return "", err
	}
	if input.Allocation != id {
		return "", errors.New("invalid worker artifact input")
	}
	expected := appdir.ArtifactPreparationResult{SpecSHA256: input.SpecSHA256, ArtifactSHA256: input.ArtifactSHA256}
	spec, err := appspec.Parse(input.Spec)
	if err != nil {
		return "", err
	}
	if start != nil && input.Image != nil {
		start(input.Image, spec.Image)
	}
	if spec.Artifacts == nil {
		digest, err := spec.Digest()
		if err != nil || digest != input.SpecSHA256 || spec.Name != input.App || input.ArtifactSHA256 != "" || len(input.Grants) != 0 {
			return "", errors.New("invalid artifact-free worker revision")
		}
		body, err := json.Marshal(expected)
		if err != nil {
			return "", err
		}
		jobCtx, cancel := context.WithDeadline(ctx, input.ExpiresAt)
		defer cancel()
		return "", api.request(jobCtx, http.MethodPost, "/artifacts/verified", body, -1, nil)
	}
	// Re-posting the enrollment's artifact request re-signs its grants (ADR-150 amendment,
	// hardening 2026-12-17): a large model can take longer than one ten-minute grant to fetch.
	refetch := func(ctx context.Context) ([]appartifact.ObjectGrant, error) {
		var again appapi.WorkerArtifactDelivery
		if err := api.request(ctx, http.MethodPost, "/artifacts", nil, -1, &again); err != nil {
			return nil, err
		}
		if again.Allocation != id || again.SpecSHA256 != expected.SpecSHA256 || again.ArtifactSHA256 != expected.ArtifactSHA256 {
			return nil, errors.New("worker artifact input changed while renewing grants")
		}
		return again.Grants, nil
	}
	return api.materialize(ctx, store, input.Organization, input.App, input.Spec, renewingGrants(input.Grants, refetch), expected, input.ExpiresAt, "/artifacts/verified")
}

func artifactPreparationClient(path, token string) (artifactClient, error) {
	base := strings.TrimRight(os.Getenv("SEMA_API_URL"), "/")
	client := hostedHTTPClient()
	if !appauth.HTTPSOrigin(base) {
		var err error
		client, err = localOrganizationHTTPClient(base)
		if err != nil {
			return artifactClient{}, errors.New("artifact preparation requires HTTPS or numeric loopback")
		}
	}
	return artifactClient{http: client, base: base + path, token: token}, nil
}

func (api artifactClient) materialize(ctx context.Context, store *appartifact.LocalStore, org, app string,
	raw json.RawMessage, grants appartifact.GrantSource, expected appdir.ArtifactPreparationResult,
	expires time.Time, resultPath string,
) (string, error) {
	spec, err := appspec.Parse(raw)
	if err != nil || spec.Artifacts == nil || spec.Name != app {
		return "", errors.New("invalid artifact preparation spec")
	}
	specDigest, err := spec.Digest()
	if err != nil || specDigest != expected.SpecSHA256 {
		return "", errors.New("artifact preparation spec identity does not match")
	}
	artifactDigest, err := spec.Artifacts.Digest()
	if err != nil || artifactDigest != expected.ArtifactSHA256 {
		return "", errors.New("artifact preparation manifest identity does not match")
	}
	jobCtx, cancel := context.WithDeadline(ctx, expires)
	defer cancel()
	downloadCtx, stopProgress := jobCtx, func() {}
	if resultPath == "/artifacts/verified" {
		stopProgress = api.reportWeightProgress(jobCtx, spec.Artifacts.Files)
		downloadCtx = appartifact.WithDownloadProgress(jobCtx, func(n int64) { weightBytes.Add(n) })
	}
	digest, report, err := store.PrepareFromObjectsRenewing(downloadCtx, org, spec, grants, appartifact.WorkerGrantRefresh)
	// The last report lands before the verification, which ends the reporting window.
	stopProgress()
	if err != nil {
		return "", err
	}
	// Counts and sizes only: how much of the bundle came from this organization's file store.
	slog.Info("artifact bundle prepared", "app", app, "downloaded_files", report.Downloaded, "downloaded_bytes", report.DownloadedBytes,
		"reused_files", report.Reused, "reused_bytes", report.ReusedBytes)
	if digest != artifactDigest {
		return "", errors.New("prepared artifact digest does not match")
	}
	body, err := json.Marshal(expected)
	if err != nil {
		return "", err
	}
	if err := api.request(jobCtx, http.MethodPost, resultPath, body, -1, nil); err != nil {
		return "", err
	}
	return digest, nil
}

func readObjectGrants(input io.Reader) ([]appartifact.ObjectGrant, error) {
	const limit = appartifact.ArtifactGrantJSONLimit
	raw, err := io.ReadAll(io.LimitReader(input, limit+1))
	var grants []appartifact.ObjectGrant
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &grants) != nil {
		return nil, errors.New("read an artifact grant array of up to 32 MiB from stdin")
	}
	return grants, nil
}

// uploadStatusLines shows each file of an artifact bundle and how much of it is stored.
func uploadStatusLines(m term.Mode, status appartifact.UploadStatus, elapsed time.Duration) []string {
	var total, stored int64
	table := term.Table{Headers: []string{"FILE", "SIZE", "STORED"}}
	for _, f := range status.Files {
		total += f.Size
		stored += min(f.Offset, f.Size)
		cell := term.Cell{Text: m.Meter(int(min(f.Offset, f.Size)*20/max(f.Size, 1)), 20, 10), Tone: term.ToneAmber}
		if f.Offset >= f.Size {
			cell = term.Cell{Text: m.Text("✓ all"), Tone: term.ToneGreen}
		}
		table.Rows = append(table.Rows, []term.Cell{term.TextCell(inert(m, f.Path)), {Text: byteSize(f.Size), Tone: term.ToneMuted}, cell})
	}
	glyph, word := term.GlyphActive, fmt.Sprintf("%s of %s stored", byteSize(stored), byteSize(total))
	if status.Complete {
		glyph, word = term.GlyphDone, "complete · "+byteSize(total)+" verified"
	}
	lines := []string{m.Render(term.Step{Glyph: glyph, Label: "Bundle", Detail: word, Elapsed: elapsed}),
		"    " + m.Paint(term.ToneMuted, status.ID), ""}
	lines = append(lines, m.RenderTable(table)...)
	if !status.Complete {
		lines = append(lines, "", m.Next("sema-app artifact upload --spec app.json --source DIR", "to resume"))
	}
	return lines
}
