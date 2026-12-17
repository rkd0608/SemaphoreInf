package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// TestPgDeployUploadsWeightsAndDeploysFromTheProject runs `sema-app deploy` with no flags inside a
// project directory against the real API and PostgreSQL: it uploads the declared weights, deploys
// the exact spec with its image proof and artifact, and then waits. No worker runs here, so the
// wait must end at the timeout with the deploy left running.
func TestPgDeployUploadsWeightsAndDeploysFromTheProject(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("set SEMA_TEST_PG to exercise sema-app deploy against PostgreSQL")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	schema := fmt.Sprintf("deploy_cli_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") }()
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	store, err := appdir.Open(ctx, dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	migrations := strings.Split(defaultAppMigrations, ",")
	for i, path := range migrations {
		migrations[i] = filepath.Join("../..", path)
	}
	if err := store.Migrate(ctx, migrations...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "deploy-owner", "deploy-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "Deploy fixtures")
	if err != nil {
		t.Fatal(err)
	}
	artifactRoot := filepath.Join(t.TempDir(), "artifacts")
	if err := os.Mkdir(artifactRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	local, err := appartifact.OpenLocal(artifactRoot)
	if err != nil {
		t.Fatal(err)
	}
	api, err := appapi.New(store, strings.Repeat("a", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalArtifactUploads(local); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	defer server.Close()

	// A project as `sema-app init` writes it, plus declared weights in ./weights.
	project := t.TempDir()
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	proofRaw, err := os.ReadFile("../../apps/starters/websocket/image-proof.json")
	if err != nil {
		t.Fatal(err)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(proofRaw, &proof); err != nil {
		t.Fatal(err)
	}
	hash := func(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }
	spec.Name = "deploy-echo"
	spec.Image = "python@" + hash(proof.Root)
	weights := bytes.Repeat([]byte{0x42}, appartifact.ChunkBytes+3)
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "model.bin", Size: int64(len(weights)), SHA256: hash(weights)},
	}}
	artifactID, err := spec.Artifacts.Digest()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"app.json": raw, "image-proof.json": proofRaw, "weights/model.bin": weights} {
		path := filepath.Join(project, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(project)
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", owner)
	t.Setenv("SEMA_ORG", org.ID)
	t.Setenv("SEMA_REGISTRY", "")

	var out bytes.Buffer
	err = runDeploy([]string{"--timeout", "3s"}, &out)
	if err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("err = %v, want the timeout that leaves the deploy running\n%s", err, out.String())
	}
	for _, want := range []string{"Uploading weights", "Deploying deploy-echo to " + org.ID} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output does not mention %q:\n%s", want, out.String())
		}
	}
	app, err := store.OrgApp(ctx, owner, org.ID, spec.Name)
	if err != nil {
		t.Fatalf("the app was not deployed: %v", err)
	}
	if app.DesiredRevision == "" || app.ResolvedImage == nil || app.ResolvedImage.Reference != spec.Image {
		t.Fatalf("deployed app = %+v", app.OrgAppStatus)
	}
	revision, err := store.OrgRevision(ctx, owner, org.ID, spec.Name, app.DesiredRevision)
	if err != nil || revision.Artifacts == nil {
		t.Fatalf("revision did not bind the weights: %v", err)
	}
	if got, _ := revision.Artifacts.Digest(); got != artifactID {
		t.Fatalf("revision artifact = %q, want %q", got, artifactID)
	}
	// Deploying again reuses the uploaded weights and the same revision.
	out.Reset()
	if err := runDeploy([]string{"--timeout", "1s"}, &out); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("second deploy: %v", err)
	}
	again, err := store.OrgApp(ctx, owner, org.ID, spec.Name)
	if err != nil || again.Version != app.Version {
		t.Fatalf("redeploying the same project created version %d (was %d): %v", again.Version, app.Version, err)
	}
	// A changed app.json on a deployed app is staged beside the running release (the API refuses
	// to replace it in place) with the same weights. No worker runs, so the candidate never
	// becomes ready: the wait ends at the timeout, names the staged deployment and leaves the
	// running release untouched.
	spec.Env = append(spec.Env, "DEPLOY_PROBE=2")
	changed, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "app.json"), changed, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err = runDeploy([]string{"--timeout", "1s"}, &out)
	if err == nil || !strings.Contains(err.Error(), "still running") || !strings.Contains(err.Error(), "sema-app deployment promote --app "+spec.Name+" --operation dep_") {
		t.Fatalf("deploying a changed spec: %v\n%s", err, out.String())
	}
	ops, err := store.OrgDeployments(ctx, owner, org.ID, spec.Name)
	if err != nil || len(ops) != 1 || ops[0].State != "staged" {
		t.Fatalf("staged deployments = %+v, %v", ops, err)
	}
	staged, err := store.OrgRevision(ctx, owner, org.ID, spec.Name, ops[0].RevisionID)
	if err != nil || staged.Artifacts == nil {
		t.Fatalf("staged revision did not bind the weights: %+v %v", staged, err)
	}
	if got, _ := staged.Artifacts.Digest(); got != artifactID {
		t.Fatalf("staged revision artifact = %q, want %q", got, artifactID)
	}
	if running, err := store.OrgApp(ctx, owner, org.ID, spec.Name); err != nil || running.ActiveRevision != app.ActiveRevision {
		t.Fatalf("staging changed the running release: %+v %v", running.OrgAppStatus, err)
	}
	// Running the same deploy again finds the same staged deployment: no second candidate.
	out.Reset()
	if err := runDeploy([]string{"--timeout", "1s"}, &out); err == nil || !strings.Contains(err.Error(), ops[0].ID) {
		t.Fatalf("repeating the staged deploy: %v\n%s", err, out.String())
	}
	if again, err := store.OrgDeployments(ctx, owner, org.ID, spec.Name); err != nil || len(again) != 1 || again[0].ID != ops[0].ID {
		t.Fatalf("repeating the deploy staged again: %+v %v", again, err)
	}
	// Every screen draws the server's real replies for this app (the golden tests use fixtures).
	root := server.URL + "/v1/orgs/" + org.ID
	for screen, path := range map[string]string{
		"app list":            root + "/apps",
		"app status":          root + "/apps/" + spec.Name + "?view=runtime",
		"deployment list":     root + "/apps/" + spec.Name + "/deployments",
		"deployment revision": root + "/apps/" + spec.Name + "/revisions/" + app.DesiredRevision,
		"app diagnostics":     root + "/apps/" + spec.Name + "/diagnostics",
		"app logs":            root + "/apps/" + spec.Name + "/logs",
		"app usage":           root + "/usage",
		"org list":            server.URL + "/v1/orgs",
		"org members":         root + "/members",
		"org audit":           root + "/audit",
		"org-key list":        root + "/keys",
	} {
		reply, err := requestCLIAPI(ctx, server.Client(), http.MethodGet, path, owner, nil, "", true)
		if err != nil {
			t.Fatalf("%s: %v", screen, err)
		}
		drawn, ok := renderScreen(screen, term.Mode{Interactive: true, Unicode: true}, reply, time.Now())
		// deploy writes no deployment operation, no worker ran and no session settled, so
		// those screens are honestly empty; the rest name the app.
		named := screen == "app list" || screen == "app status" || screen == "deployment revision" || screen == "app diagnostics"
		if !ok || (named && !strings.Contains(drawn, spec.Name)) {
			t.Fatalf("%s did not draw the real reply:\n%s\n%s", screen, reply, drawn)
		}
	}
	// The previous CLI release decodes the real runtime status reply (N-1 compatibility).
	statusReply, err := requestCLIAPI(ctx, server.Client(), http.MethodGet, root+"/apps/"+spec.Name+"?view=runtime", owner, nil, "", true)
	if err != nil {
		t.Fatal(err)
	}
	var previous struct {
		Data n1OrgApp `json:"data"`
	}
	if err := json.Unmarshal(statusReply, &previous); err != nil || previous.Data.App != spec.Name || previous.Data.DesiredRevision == "" {
		t.Fatalf("the previous CLI release cannot read the runtime status: %v\n%s", err, statusReply)
	}
	// Plan 26 J3c: `sema-app app delete` with no flags deletes the project's app. No worker ran,
	// so retirement is confirmed by the request itself.
	if err := runClient("app", []string{"delete", "--wait", "5s", "--yes"}); err != nil {
		t.Fatalf("app delete: %v", err)
	}
	deleted, err := store.OrgAppDeletionStatus(ctx, owner, org.ID, spec.Name)
	if err != nil || deleted.Phase != "deleted" {
		t.Fatalf("after app delete: %+v %v", deleted, err)
	}
}
