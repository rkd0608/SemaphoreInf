package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Updating a running app in one command. The API takes a changed release for a running app only
// as a staged deployment (Plan 29 M3), so `sema-app deploy` stages it, waits until the candidate
// has a ready replica, promotes it and waits until it serves. The running release keeps serving
// until the promotion; if the candidate never becomes ready, nothing changes for clients.

// errStageRequired is the API's refusal to replace a running app's release in place.
var errStageRequired = errors.New("the app is running a different release; the change must be staged")

// stagedDeploySteps are the deployment API calls for updating a running app.
type stagedDeploySteps interface {
	// revision reads a revision: its spec digest and the secret versions it binds, so a staged
	// update keeps them.
	revision(ctx context.Context, org, app, revision string) (appdir.OrgRevision, error)
	stageDeployment(ctx context.Context, org, app, key string, spec, proof []byte, artifactID string, refs []string) (appdir.OrgDeployment, error)
	deployment(ctx context.Context, org, app, operation string) (appdir.OrgDeployment, error)
	promoteDeployment(ctx context.Context, org, app, operation string) (appdir.OrgDeployment, error)
}

// stagedCandidate is a staged deployment the wait promotes once it is ready.
type stagedCandidate struct {
	steps     stagedDeploySteps
	operation string
	revision  string
	promoted  bool
}

// stageGuidance is the manual path, for a deploy that cannot stage itself.
func stageGuidance(app string) error {
	return usageError(fmt.Sprintf("%s is already deployed with a different app.json, and this client cannot stage the update.\n"+
		"  Stage the change, then promote it once its candidate is ready:\n"+
		"    sema-app deployment stage --spec app.json --idempotency-key <any-unique-key>\n"+
		"    sema-app deployment status --app %s --operation <id>    (wait for candidate_ready)\n"+
		"    sema-app deployment promote --app %s --operation <id>", app, app, app))
}

// stagedDeployKey names this exact release for the deployments API, so running the same deploy
// again (after Ctrl-C or a lost connection) finds the same staged deployment instead of starting
// a second candidate. The API refuses a key reused for a different request.
func stagedDeployKey(org, app string, spec, proof []byte, artifactID string, refs []string) string {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(org), []byte(app), spec, proof, []byte(artifactID), []byte(strings.Join(refs, ","))} {
		_, _ = fmt.Fprintf(h, "%d:", len(part))
		_, _ = h.Write(part)
	}
	return "deploy-" + hex.EncodeToString(h.Sum(nil))[:32]
}

// runStagedUpdate stages spec beside the running release and waits for it to go live.
func runStagedUpdate(ctx context.Context, plan deployPlan, steps deploySteps, staged stagedDeploySteps, spec, proof []byte, artifactID string, view deployView) (deployedStatus, error) {
	task := view.start("Staging the update", fmt.Sprintf("%s is running another release; staging this one beside it", plan.name))
	done := plan.trace.phase("api_stage")
	op, current, refs, unchanged, err := stageRelease(ctx, plan, steps, staged, spec, proof, artifactID)
	done(err)
	if unchanged {
		// The API asked for a stage only because this deploy sends no secret versions; the
		// running release already is this app.json and keeps its own.
		task.end(nil, "Unchanged", current.ActiveRevision)
		view.plain("%s already runs this app.json (%s); nothing to stage.", plan.name, revisionDetail(current.ActiveRevision))
		return waitForDeploy(ctx, plan, steps, current, view)
	}
	task.end(err, "Staged", op.ID)
	if err != nil {
		return current, fmt.Errorf("stage %s: %w", plan.name, err)
	}
	view.plain("Staged %s (%s). The running release keeps serving until a new replica is ready; then deploy promotes it.", op.ID, revisionDetail(op.RevisionID))
	if len(refs) > 0 {
		view.plain("  Kept the running release's secret versions: %s. To bind newer ones, stage with: sema-app deployment stage --secret-versions <ids>", strings.Join(refs, ", "))
	}
	current.DesiredRevision = op.RevisionID
	candidate := &stagedCandidate{steps: staged, operation: op.ID, revision: op.RevisionID, promoted: op.State == "promoted"}
	done = plan.trace.phase("wait_for_ready")
	status, err := waitForDeployCandidate(ctx, plan, steps, current, view, candidate)
	done(err)
	return status, err
}

// stageRelease reads the running release, keeps its secret versions and stages the new spec.
// unchanged reports that the running release already is this spec, with a digest-pinned image.
func stageRelease(ctx context.Context, plan deployPlan, steps deploySteps, staged stagedDeploySteps, spec, proof []byte, artifactID string) (op appdir.OrgDeployment, current deployedStatus, refs []string, unchanged bool, err error) {
	current, err = steps.appStatus(ctx, plan.org, plan.name)
	if err != nil {
		return op, current, nil, false, fmt.Errorf("read the running release: %w", err)
	}
	if current.ActiveRevision != "" {
		running, err := staged.revision(ctx, plan.org, plan.name, current.ActiveRevision)
		if err != nil {
			return op, current, nil, false, fmt.Errorf("read the running release's secret versions: %w", err)
		}
		if sameRelease(spec, running) && current.DesiredRevision == current.ActiveRevision {
			return op, current, nil, true, nil
		}
		refs = running.SecretVersions
	}
	key := stagedDeployKey(plan.org, plan.name, spec, proof, artifactID, refs)
	op, err = staged.stageDeployment(ctx, plan.org, plan.name, key, spec, proof, artifactID, refs)
	if err == nil && !stageIsCurrent(op, current) {
		// This exact release was staged before and that attempt ended: cancelled, replaced by
		// another stage, or promoted and since replaced (deploying A, then B, then A again).
		// Stage it again under a new key.
		op, err = staged.stageDeployment(ctx, plan.org, plan.name, key+"-"+time.Now().UTC().Format("20060102t150405"), spec, proof, artifactID, refs)
	}
	return op, current, refs, false, err
}

// stageIsCurrent is a stage reply the wait can follow: still staged, or promoted and running.
func stageIsCurrent(op appdir.OrgDeployment, current deployedStatus) bool {
	switch op.State {
	case "staged":
		return true
	case "promoted":
		return op.RevisionID == current.ActiveRevision
	}
	return false
}

// sameRelease reports that spec is exactly the running revision's spec and pins its image by
// digest, so staging it would start a new replica of what already runs. A tag-only image may
// have moved, so it always stages.
func sameRelease(spec []byte, running appdir.OrgRevision) bool {
	parsed, err := appspec.Parse(spec)
	if err != nil || !strings.Contains(parsed.Image, "@sha256:") {
		return false
	}
	digest, err := parsed.Digest()
	return err == nil && running.SpecSHA256 != "" && digest == running.SpecSHA256
}

// advance promotes the candidate once it has a ready replica. It returns an error only when the
// staged deployment can no longer go live (another stage replaced it, or it was cancelled).
func (c *stagedCandidate) advance(ctx context.Context, plan deployPlan, view deployView, task *deployTask) error {
	if c == nil || c.promoted {
		return nil
	}
	op, err := c.steps.deployment(ctx, plan.org, plan.name, c.operation)
	if err != nil {
		return nil // a failed read is retried on the next poll
	}
	switch op.State {
	case "promoted":
		c.promoted = true
		return nil
	case "staged":
	default:
		return fmt.Errorf("staged deployment %s was %s before it could be promoted (another deploy or `deployment stage` replaced it, or it was cancelled); the running release is unchanged", c.operation, op.State)
	}
	if !op.CandidateReady {
		return nil
	}
	if _, err := c.steps.promoteDeployment(ctx, plan.org, plan.name, c.operation); err != nil {
		var refused cliHTTPError
		if errors.As(err, &refused) && refused.code == "candidate_unready" {
			return nil // the ready replica went away; wait for another
		}
		if errors.As(err, &refused) && refused.status < 500 && refused.status != http.StatusTooManyRequests {
			return fmt.Errorf("promote %s: %w", c.operation, err)
		}
		return nil // a transient failure is retried on the next poll
	}
	c.promoted = true
	view.plain("  promoted %s; moving traffic to %s", c.operation, c.revision)
	task.println(view.mode.Render(term.Step{Glyph: term.GlyphDone, Label: "Promoted", Detail: c.operation}))
	return nil
}

// isLive reports that status serves the candidate's revision (or there is no candidate).
func (c *stagedCandidate) isLive(status deployedStatus) bool {
	return deployIsLive(status) && (c == nil || status.ActiveRevision == c.revision)
}

// failedHint tells the developer how to drop a staged deployment whose candidate cannot start.
func (c *stagedCandidate) failedHint(app string) string {
	if c == nil || c.promoted {
		return ""
	}
	return fmt.Sprintf("The staged deployment %s stays staged and the running release keeps serving; fix app.json and deploy again, or drop it with: sema-app deployment cancel --app %s --operation %s",
		c.operation, app, c.operation)
}

// stoppedHint tells the developer how to finish an unpromoted staged deployment by hand.
func (c *stagedCandidate) stoppedHint(app string) string {
	if c == nil || c.promoted {
		return ""
	}
	return fmt.Sprintf("The staged deployment %s is not promoted yet; the running release keeps serving. Once `sema-app deployment status --app %s --operation %s` shows candidate_ready, promote it with: sema-app deployment promote --app %s --operation %s",
		c.operation, app, c.operation, app, c.operation)
}

// -- deployments API calls ----------------------------------------------------------------------

func (s cliDeploySteps) deploymentRequest(ctx context.Context, method, org, app, path, key string, body any, into any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	client, token, err := organizationAPIClient(ctx, s.base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	data, err := requestCLIAPI(ctx, client, method, s.base+"/v1/orgs/"+url.PathEscape(org)+"/apps/"+url.PathEscape(app)+path, token, body, key, true)
	if err != nil {
		return err
	}
	reply := struct {
		Data any `json:"data"`
	}{Data: into}
	if err := json.Unmarshal(data, &reply); err != nil {
		return errors.New("the API returned an invalid deployment reply")
	}
	return nil
}

func (s cliDeploySteps) revision(ctx context.Context, org, app, revision string) (appdir.OrgRevision, error) {
	var row appdir.OrgRevision
	err := s.deploymentRequest(ctx, http.MethodGet, org, app, "/revisions/"+url.PathEscape(revision), "", nil, &row)
	return row, err
}

func (s cliDeploySteps) stageDeployment(ctx context.Context, org, app, key string, spec, proof []byte, artifactID string, refs []string) (appdir.OrgDeployment, error) {
	payload := map[string]any{"spec": json.RawMessage(spec)}
	if len(proof) > 0 {
		payload["image_proof"] = json.RawMessage(proof)
	}
	if artifactID != "" {
		payload["artifact_id"] = artifactID
	}
	if len(refs) > 0 {
		payload["secret_versions"] = refs
	}
	var op appdir.OrgDeployment
	err := s.deploymentRequest(ctx, http.MethodPost, org, app, "/deployments", key, payload, &op)
	if err == nil && op.ID == "" {
		err = errors.New("the API returned a staged deployment without an ID")
	}
	return op, err
}

func (s cliDeploySteps) deployment(ctx context.Context, org, app, operation string) (appdir.OrgDeployment, error) {
	var op appdir.OrgDeployment
	err := s.deploymentRequest(ctx, http.MethodGet, org, app, "/deployments/"+url.PathEscape(operation), "", nil, &op)
	return op, err
}

func (s cliDeploySteps) promoteDeployment(ctx context.Context, org, app, operation string) (appdir.OrgDeployment, error) {
	var op appdir.OrgDeployment
	err := s.deploymentRequest(ctx, http.MethodPost, org, app, "/deployments/"+url.PathEscape(operation)+"/promote", "", nil, &op)
	return op, err
}
