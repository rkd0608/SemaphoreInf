package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type remoteDeployReceipt struct {
	Version   int    `json:"version"`
	Origin    string `json:"origin"`
	Org       string `json:"organization"`
	App       string `json:"app"`
	Identity  string `json:"request_sha256"`
	Key       string `json:"operation_key"`
	Operation string `json:"operation_id,omitempty"`
	Artifact  string `json:"artifact_id,omitempty"`
}

type remoteDeployClient struct {
	client                *http.Client
	token, base, org, app string
	trace                 *deployTrace
}

func (c remoteDeployClient) path() string {
	return c.base + "/v1/orgs/" + url.PathEscape(c.org) + "/apps/" + url.PathEscape(c.app) + "/deploy-operations"
}
func (c remoteDeployClient) call(ctx context.Context, method, path string, body any, key string, target any) error {
	call, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	raw, err := requestCLIAPI(call, c.client, method, c.path()+path, c.token, body, key, true)
	if err != nil {
		return err
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil || len(envelope.Data) == 0 {
		return errors.New("invalid deployment operation response")
	}
	if target != nil && json.Unmarshal(envelope.Data, target) != nil {
		return errors.New("invalid deployment operation data")
	}
	return nil
}
func runRemoteDeploy(parent context.Context, plan deployPlan, base string, newBuild bool, out io.Writer) (resultErr error) {
	finish := plan.trace.phase("remote_deployment")
	defer func() { finish(resultErr) }()
	if !plan.build || !plan.dockerfile {
		return errors.New("remote build requires a Dockerfile")
	}
	if plan.pinnedWeights > 0 {
		if err := writeFileAtomic(plan.specPath, plan.raw, 0o644); err != nil {
			return err
		}
	}
	// The image is the build's output. Permit scaffold tags while validating the
	// rest of the spec against the exact contract before any remote mutation.
	var spec appspec.Spec
	if err := json.Unmarshal(plan.raw, &spec); err != nil {
		return err
	}
	spec.Image = "placeholder.invalid/remote-build@sha256:" + strings.Repeat("0", 64)
	normalized, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	plan.raw = normalized
	// Validate the selected execution contract before any registration or upload.
	if _, err := appdir.ParseOrgSpec(plan.name, plan.raw); err != nil {
		return fmt.Errorf("remote build deployment spec: %w", err)
	}
	ctx, cancel := context.WithTimeout(parent, plan.timeout)
	defer cancel()
	source, err := buildsource.Capture(ctx, plan.dir, "Dockerfile")
	if err != nil {
		return err
	}
	defer source.Close()
	manifest := source.Manifest()
	sourceDigest, err := manifest.Digest()
	if err != nil {
		return err
	}
	archive, err := os.CreateTemp("", "sema-build-source-*.tar")
	if err != nil {
		return err
	}
	defer func() { archive.Close(); os.Remove(archive.Name()) }()
	archiveDigest, err := source.WriteArchive(ctx, archive)
	if err != nil {
		return err
	}
	size, err := archive.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	identity := fmt.Sprintf("%x", sha256.Sum256(append([]byte(sourceDigest+"\x00"), plan.raw...)))
	directory := filepath.Join(plan.dir, ".sema", "remote-deployments")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	path := filepath.Join(directory, fmt.Sprintf("%x.json", sha256.Sum256([]byte(base+"\x00"+plan.org+"\x00"+plan.name))))
	saved := remoteDeployReceipt{Version: 1, Origin: base, Org: plan.org, App: plan.name, Identity: identity, Key: "build_" + rand.Text()}
	prior, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(prior, &saved) != nil || saved.Version != 1 || saved.Origin != base || saved.Org != plan.org || saved.App != plan.name || saved.Key == "" {
			return errors.New("invalid saved remote deployment receipt")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	hadReceipt := err == nil
	client, token, err := organizationAPIClient(ctx, base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	api := remoteDeployClient{client: client, token: token, base: base, org: plan.org, app: plan.name, trace: plan.trace}
	serviceRaw, err := requestCLIAPI(ctx, client, http.MethodGet, base+"/v1/orgs/"+url.PathEscape(plan.org)+"/build-service", token, nil, "", true)
	if err != nil {
		return fmt.Errorf("remote builds are unavailable for this origin: %w", err)
	}
	var service struct {
		Data map[string]string `json:"data"`
	}
	if json.Unmarshal(serviceRaw, &service) != nil || len(service.Data["config_sha256"]) != 71 {
		return errors.New("API returned no configured remote build service")
	}
	if spec.Artifacts != nil {
		maximum, err := strconv.ParseInt(service.Data["weight_preparation_max_bytes"], 10, 64)
		if err != nil || maximum <= 0 {
			return errors.New("remote weight preparation is unavailable for this origin")
		}
		var total int64
		for _, file := range spec.Artifacts.Files {
			if file.Size > maximum-total {
				return errors.New("weights exceed the remote build service's bundle limit")
			}
			total += file.Size
		}
	}
	if hadReceipt && saved.Operation == "" {
		var found appdir.OrgManagedDeployment
		err := api.call(ctx, http.MethodGet, "?key="+url.QueryEscape(saved.Key), nil, "", &found)
		if err == nil && found.ID != "" {
			saved.Operation = found.ID
			raw, _ := json.MarshalIndent(saved, "", "  ")
			if err := writeFileAtomic(path, append(raw, '\n'), 0o600); err != nil {
				return err
			}
		} else {
			var status cliHTTPError
			if !errors.As(err, &status) || status.status != http.StatusNotFound {
				return fmt.Errorf("recover deployment by operation key: %w", err)
			}
		}
	}
	if saved.Operation != "" {
		var previous appdir.OrgManagedDeployment
		if err := api.call(ctx, http.MethodGet, "/"+saved.Operation, nil, "", &previous); err != nil {
			return err
		}
		if previous.State == "running" && (saved.Identity != identity || newBuild) {
			return fmt.Errorf("operation %s is still running; wait or explicitly cancel it before starting another build", previous.ID)
		}
		if saved.Identity != identity || newBuild {
			saved = remoteDeployReceipt{Version: 1, Origin: base, Org: plan.org, App: plan.name, Identity: identity, Key: "build_" + rand.Text()}
		} else if previous.State != "running" || previous.Reason != "awaiting_source" {
			return waitRemoteDeploy(ctx, api, previous.ID, plan.poll, out)
		}
	} else if saved.Identity != identity {
		return errors.New("an earlier submission has an uncertain response; restore its source and retry before changing the request")
	}
	save := func() error {
		raw, err := json.MarshalIndent(saved, "", "  ")
		if err != nil {
			return err
		}
		return writeFileAtomic(path, append(raw, '\n'), 0o600)
	}
	if err := save(); err != nil {
		return err
	} // identity/key precede every mutation
	artifactID := ""
	if spec.Artifacts != nil {
		expected, err := spec.Artifacts.Digest()
		if err != nil {
			return err
		}
		if plan.publicImport != nil {
			artifactID, err = (cliDeploySteps{base: base, trace: plan.trace}).importArtifacts(ctx, plan.org, plan.name, *plan.publicImport)
		} else {
			if plan.weights == "" {
				return errors.New("remote build requires the declared weights directory or artifact-source.json")
			}
			// Reuse the resumable uploader with this invocation's cancellation/deadline.
			client.Timeout = 0
			uploader := artifactClient{http: client, base: base + "/v1/orgs/" + url.PathEscape(plan.org) + "/apps/" + url.PathEscape(plan.name) + "/artifacts", token: token}
			status, uploadErr := uploader.upload(ctx, *spec.Artifacts, plan.weights, false, nil)
			err = uploadErr
			artifactID = status.ID
			if err == nil && !status.Complete {
				err = errors.New("weights upload did not complete")
			}
		}
		if err != nil {
			return err
		}
		if artifactID != expected {
			return errors.New("weights upload differs from the deployment manifest")
		}
		saved.Artifact = artifactID
		if err := save(); err != nil {
			return err
		}
	}
	var op appdir.OrgManagedDeployment
	if err := api.call(ctx, http.MethodPost, "/source", appdir.BuildSourceRequest{Source: manifest, Spec: plan.raw, ArtifactID: artifactID, BuildConfigSHA256: service.Data["config_sha256"]}, saved.Key, &op); err != nil {
		return fmt.Errorf("register remote source (retry the same command to recover): %w", err)
	}
	saved.Operation = op.ID
	if err := save(); err != nil {
		return err
	}
	resume := fmt.Sprintf("sema-app deploy-operation wait --org %s --app %s --operation %s", plan.org, plan.name, op.ID)
	if m := writerMode(out); m.Interactive {
		_ = term.Println(out, strings.Join(remoteStartedLines(m, plan.name, op.ID, path, resume), "\n"))
	} else {
		say(out, "Remote deployment: %s", op.ID)
		say(out, "Receipt: %s", path)
		say(out, "Resume: %s", resume)
	}
	if op.State == "running" && op.Reason == "awaiting_source" {
		var upload appdir.BuildSourceUpload
		err := api.call(ctx, http.MethodPost, "/"+op.ID+"/source-upload", appdir.BuildSourceUploadRequest{ArchiveSHA256: archiveDigest, ArchiveBytes: size}, "", &upload)
		if err != nil {
			return fmt.Errorf("source upload grant pending (retry after an unfinished grant expires; the operation is preserved): %w", err)
		}
		if upload.State != "verified" {
			if upload.Token == "" || upload.ID == "" {
				return errors.New("source upload returned no scoped grant")
			}
			request, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/v1/build-source-uploads/"+url.PathEscape(upload.ID), io.NewSectionReader(archive, 0, size))
			if err != nil {
				return err
			}
			request.ContentLength = size
			request.Header.Set("Authorization", "Bearer "+upload.Token)
			response, err := client.Do(request)
			if err != nil {
				return errors.New("source upload acknowledgement was lost; retry the same command to read the durable operation")
			}
			_, copyErr := io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
			response.Body.Close()
			if copyErr != nil || response.StatusCode >= 300 {
				return fmt.Errorf("source upload did not complete (HTTP %d); retry the same command", response.StatusCode)
			}
		}
	}
	return waitRemoteDeploy(ctx, api, op.ID, plan.poll, out)
}

func waitRemoteDeploy(ctx context.Context, api remoteDeployClient, id string, poll time.Duration, out io.Writer) (err error) {
	defer func() {
		if ctx.Err() != nil {
			err = fmt.Errorf("stopped waiting; deployment %s continues on the server: %w", id, ctx.Err())
		}
	}()
	m := writerMode(out)
	after := int64(-1)
	previous := ""
	preparationPrevious := ""
	canReadLogs := true
	for {
		var op appdir.OrgManagedDeployment
		if err := api.call(ctx, http.MethodGet, "/"+url.PathEscape(id), nil, "", &op); err != nil {
			return err
		}
		if api.trace != nil {
			api.trace.RemoteOperation, api.trace.BuildJob, api.trace.Source, api.trace.PublishedImage = id, op.BuildJobID, op.SourceSHA256, op.Image
			api.trace.AppID, api.trace.Revision = op.AppID, op.RevisionID
			api.trace.Artifact = op.ArtifactID
			if op.State == "succeeded" {
				elapsed := time.Since(api.trace.began).Seconds()
				api.trace.ReadySeconds = &elapsed
			}
			api.trace.checkpoint()
		}
		if op.PreparationReason != "" {
			state := fmt.Sprintf("Weight preparation: %s (attempt %d of 3)", op.PreparationReason, op.PreparationAttempts)
			if state != preparationPrevious && m.Interactive {
				_ = term.Println(out, m.Render(term.Step{Glyph: term.GlyphWarn, Label: "Weights", Detail: fmt.Sprintf("%s · attempt %d of 3", op.PreparationReason, op.PreparationAttempts)}))
				preparationPrevious = state
			} else if state != preparationPrevious {
				say(out, "  %s", state)
				preparationPrevious = state
			}
		}
		// Drain every bounded page before observing terminal completion.
		for canReadLogs {
			var logs []appdir.BuildLog
			if err := api.call(ctx, http.MethodGet, fmt.Sprintf("/%s/logs?after=%d", url.PathEscape(id), after), nil, "", &logs); err != nil {
				var refused cliHTTPError
				if errors.As(err, &refused) && refused.status == http.StatusForbidden {
					canReadLogs = false
					if m.Interactive {
						_ = term.Println(out, "  "+m.Paint(term.ToneMuted, "Build logs need logs:read; following the deployment's state instead."))
						break
					}
					say(out, "Build logs require logs:read; following deployment status.")
					break
				}
				return err
			}
			for _, log := range logs {
				if log.Sequence != after+1 {
					return errors.New("build log sequence differs from its replay cursor")
				}
				if m.Interactive {
					printBuildLog(dimWriter{m: m, out: out}, log.Content)
				} else {
					printBuildLog(out, log.Content)
				}
				after = log.Sequence
			}
			if len(logs) < 16 {
				break
			}
		}
		if op.Reason != previous && m.Interactive {
			glyph := term.GlyphActive
			if op.State == "succeeded" {
				glyph = term.GlyphDone
			} else if op.State != "running" {
				glyph = term.GlyphFail
			}
			_ = term.Println(out, m.Render(term.Step{Glyph: glyph, Label: op.State, Detail: strings.ReplaceAll(op.Reason, "_", " ")}))
			previous = op.Reason
		} else if op.Reason != previous {
			say(out, "Deployment %s: %s (%s)", id, op.State, op.Reason)
			previous = op.Reason
		}
		if op.State == "succeeded" && m.Interactive {
			_ = term.Println(out, strings.Join([]string{"",
				"  " + m.Glyph(term.GlyphDone) + " " + m.Paint(term.ToneText, "Live ") + m.Bold(api.app) + "  " + m.Paint(term.ToneDim, m.Text(op.RevisionID+" · "+shortImage(m, op.Image))),
				m.Next("sema-app connect --org "+api.org+" --app "+api.app, "try it"),
			}, "\n"))
			return nil
		}
		if op.State == "succeeded" {
			say(out, "Live revision: %s; image: %s", op.RevisionID, op.Image)
			say(out, "Try it: sema-app connect --org %s --app %s", api.org, api.app)
			return nil
		}
		if op.State != "running" {
			return fmt.Errorf("deployment %s %s: %s", id, op.State, op.Reason)
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Never interpret terminal control sequences from untrusted Dockerfile output.
func printBuildLog(out io.Writer, raw []byte) {
	safe := strings.Map(func(r rune) rune {
		if (r < 32 && r != '\n' && r != '\t') || (r >= 127 && r <= 159) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(string(raw), "�"))
	fmt.Fprint(out, safe)
}

func runDeployOperation(action string, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app deploy-operation "+action, flag.ContinueOnError)
	flags.SetOutput(out)
	org := flags.String("org", "", "organization")
	app := flags.String("app", "", "app name")
	id := flags.String("operation", "", "durable deployment operation ID")
	key := flags.String("key", "", "find: operation key from the local receipt")
	timeout := flags.Duration("timeout", defaultDeployTimeout, "maximum wait; operation continues after disconnect")
	after := flags.Int64("after", -1, "logs: last sequence already read")
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 || (action != "service" && (*app == "" || (action != "find" && !strings.HasPrefix(*id, "mdp_")))) || (action == "find" && (*key == "" || len(*key) > 80)) || *timeout <= 0 || *after < -1 {
		return usageError("deploy-operation status|wait|logs|cancel --org ORG --app APP --operation ID")
	}
	base := apiBase()
	if base == "" {
		return errors.New("no API origin")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	client, token, err := organizationAPIClient(ctx, base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	api := remoteDeployClient{client: client, token: token, base: base, org: orgFor(*org, base), app: *app}
	if action == "service" {
		raw, err := requestCLIAPI(ctx, client, http.MethodGet, base+"/v1/orgs/"+url.PathEscape(api.org)+"/build-service", token, nil, "", true)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, string(raw))
		return err
	}
	if action == "wait" {
		return waitRemoteDeploy(ctx, api, *id, deployPollInterval, out)
	}
	if action == "find" {
		var op appdir.OrgManagedDeployment
		if err := api.call(ctx, http.MethodGet, "?key="+url.QueryEscape(*key), nil, "", &op); err != nil {
			return err
		}
		return printOperation(out, op)
	}
	if action == "logs" {
		var logs []appdir.BuildLog
		if err := api.call(ctx, http.MethodGet, fmt.Sprintf("/%s/logs?after=%d", url.PathEscape(*id), *after), nil, "", &logs); err != nil {
			return err
		}
		if m := writerMode(out); m.Interactive {
			for _, log := range logs {
				printBuildLog(out, log.Content)
			}
			if len(logs) > 0 {
				_ = term.Println(out, "\n"+m.Next(fmt.Sprintf("sema-app deploy-operation logs --app %s --operation %s --after %d", *app, *id, logs[len(logs)-1].Sequence), "read the next page"))
			}
			return nil
		}
		return json.NewEncoder(out).Encode(logs)
	}
	var op appdir.OrgManagedDeployment
	method, path := http.MethodGet, "/"+url.PathEscape(*id)
	if action == "cancel" {
		method = http.MethodPost
		path += "/cancel"
	}
	if err := api.call(ctx, method, path, nil, "", &op); err != nil {
		return err
	}
	return printOperation(out, op)
}

// printOperation is one durable remote deployment: a card at a terminal, JSON otherwise.
func printOperation(out io.Writer, op appdir.OrgManagedDeployment) error {
	m := writerMode(out)
	if !m.Interactive {
		return json.NewEncoder(out).Encode(op)
	}
	_, err := fmt.Fprintln(out, strings.Join(operationLines(m, op, time.Now()), "\n"))
	return err
}

func operationLines(m term.Mode, op appdir.OrgManagedDeployment, now time.Time) []string {
	tone := term.ToneAmber
	switch op.State {
	case "succeeded":
		tone = term.ToneGreen
	case "failed", "cancelled":
		tone = term.ToneError
	}
	fields := []term.Field{
		{Label: "State", Value: m.Paint(tone, m.State(term.ToneNone, op.State, op.State == "running")) + m.Paint(term.ToneMuted, "  "+strings.ReplaceAll(op.Reason, "_", " "))},
	}
	add := func(label, value string) {
		if value != "" {
			fields = append(fields, term.Field{Label: label, Value: m.Paint(term.ToneMuted, value)})
		}
	}
	add("Build", strings.TrimSpace(op.BuildState+" "+op.BuildJobID))
	add("Image", shortImage(m, op.Image))
	add("Revision", op.RevisionID)
	if op.PreparationReason != "" {
		add("Weights", fmt.Sprintf("%s · attempt %d of 3", op.PreparationReason, op.PreparationAttempts))
	}
	add("Started", ago(op.CreatedAt, now))
	if op.State == "running" && !op.Deadline.IsZero() {
		add("Deadline", until(op.Deadline, now))
	}
	lines := append([]string{m.Header("deploy-operation", op.App+m.Text(" · "+op.ID)), ""}, m.RenderCard(fields)...)
	if op.State == "running" {
		lines = append(lines, "", m.Next("sema-app deploy-operation wait --app "+op.App+" --operation "+op.ID, "follow it"))
	}
	return lines
}

// dimWriter shows streamed build output quietly beneath the deployment's own lines.
type dimWriter struct {
	m   term.Mode
	out io.Writer
}

func (w dimWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(w.out, w.m.Paint(term.ToneDim, string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// remoteStartedLines names the durable operation and how to resume watching it.
func remoteStartedLines(m term.Mode, app, id, receipt, resume string) []string {
	return append(append([]string{m.Header("deploy", app+m.Text(" · remote build")), ""},
		m.RenderCard([]term.Field{
			{Label: "Operation", Value: m.Paint(term.ToneText, id)},
			{Label: "Receipt", Value: m.Paint(term.ToneMuted, receipt)},
		})...),
		"  "+m.Paint(term.ToneDim, "Ctrl-C stops watching; the deployment continues. To watch again:"),
		m.Next(resume, ""), "")
}
