package appapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type importPublishFunc func(context.Context, string, string, appspec.ArtifactManifest, map[string]string, *appartifact.PublicImporter) (string, appartifact.PrepareReport, error)

func (f importPublishFunc) ImportPublic(ctx context.Context, org, app string, m appspec.ArtifactManifest, s map[string]string, p *appartifact.PublicImporter) (string, appartifact.PrepareReport, error) {
	return f(ctx, org, app, m, s, p)
}
func TestPgPublicArtifactImportRoutesAndRunner(t *testing.T) {
	store := pilotTestStore(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql", migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0077_app_incarnations.sql", migrations+"0079_public_artifact_imports.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(t.Context(), "import-owner", "import@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(t.Context(), owner, "imports")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	// Only publication is injected: the real PostgreSQL queue and HTTP authorization run.
	s.objects, err = appartifact.NewObjectStore(s3.New(s3.Options{}), "unused-fixture")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := appartifact.NewPublicImporter([]string{"models.example"}, time.Minute)
	if err := s.EnablePublicArtifactImports(p); err != nil {
		t.Fatal(err)
	}
	s.importPublisher = importPublishFunc(func(_ context.Context, organization, app string, m appspec.ArtifactManifest, _ map[string]string, _ *appartifact.PublicImporter) (string, appartifact.PrepareReport, error) {
		if organization != org.ID || app != "echo" {
			t.Fatal("worker scope changed")
		}
		id, err := m.Digest()
		return id, appartifact.PrepareReport{DownloadedBytes: 4}, err
	})
	h := s.Handler()
	root := "/v1/orgs/" + org.ID + "/apps/echo/artifact-imports"
	req := appdir.ArtifactImportRequest{Manifest: appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{Path: "weights", Size: 4, SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("data")))}}}, Sources: map[string]string{"weights": "https://models.example/file"}, SourceRevision: "pinned-v1"}
	code, env, raw := call(t, h, http.MethodPost, root, owner, req)
	if code != http.StatusAccepted {
		t.Fatalf("create %d %s", code, raw)
	}
	id := env.Data.(map[string]any)["id"].(string)
	if strings.Contains(raw, "models.example") || strings.Contains(raw, "sources") {
		t.Fatal("status leaked source")
	}
	code, env, raw = call(t, h, http.MethodPost, root, owner, req)
	if code != http.StatusAccepted || env.Data.(map[string]any)["id"] != id {
		t.Fatalf("idempotency %d %s", code, raw)
	}
	if worked, err := s.runArtifactImport(t.Context()); err != nil || !worked {
		t.Fatalf("worker %v %v", worked, err)
	}
	code, env, raw = call(t, h, http.MethodGet, root+"/"+id, owner, nil)
	if code != 200 || env.Data.(map[string]any)["state"] != "succeeded" || env.Data.(map[string]any)["artifact_id"] == "" {
		t.Fatalf("success %d %s", code, raw)
	}
	reader, err := store.IssueOrgServiceKey(t.Context(), owner, org.ID, "reader", []string{appdir.OrgReadApps}, 60)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := call(t, h, http.MethodPost, root, reader.Token, req); code != 403 {
		t.Fatal("reader wrote", code)
	}
	if code, _, _ := call(t, h, http.MethodGet, root+"/"+id, "invalid", nil); code != 401 {
		t.Fatal("invalid read", code)
	}
	req.Sources["weights"] = "https://unapproved.example/file"
	if code, _, _ := call(t, h, http.MethodPost, root, owner, req); code != 400 {
		t.Fatal("unapproved host queued", code)
	}
	req.Sources["weights"] = "https://models.example/file?token=private"
	if code, _, _ := call(t, h, http.MethodPost, root, owner, req); code != 400 {
		t.Fatal("query queued", code)
	}
	req.Sources["weights"] = "https://models.example/file"
	req.SourceRevision = "cancel-v2"
	code, env, raw = call(t, h, http.MethodPost, root, owner, req)
	if code != 202 {
		t.Fatal(raw)
	}
	cancelID := env.Data.(map[string]any)["id"].(string)
	if code, env, raw = call(t, h, http.MethodDelete, root+"/"+cancelID, owner, nil); code != 200 || env.Data.(map[string]any)["state"] != "cancelled" {
		t.Fatal(raw)
	}
	// A failure never exports the backend's URL or error string.
	req.SourceRevision = "failure-v3"
	code, env, raw = call(t, h, http.MethodPost, root, owner, req)
	if code != 202 {
		t.Fatal(raw)
	}
	failID := env.Data.(map[string]any)["id"].(string)
	s.importPublisher = importPublishFunc(func(context.Context, string, string, appspec.ArtifactManifest, map[string]string, *appartifact.PublicImporter) (string, appartifact.PrepareReport, error) {
		return "", appartifact.PrepareReport{}, errors.New("https://models.example/private-source-error")
	})
	if worked, err := s.runArtifactImport(t.Context()); err != nil || !worked {
		t.Fatal(worked, err)
	}
	code, env, raw = call(t, h, http.MethodGet, root+"/"+failID, owner, nil)
	if code != 200 || env.Data.(map[string]any)["failure_code"] != "import_failed" || strings.Contains(raw, "private-source-error") || env.Data.(map[string]any)["artifact_id"] != nil {
		t.Fatalf("failure %d %s", code, raw)
	}
	// A known storage refusal reaches the customer as its own code, message and docs link.
	req.SourceRevision = "inventory-v5"
	code, env, raw = call(t, h, http.MethodPost, root, owner, req)
	if code != 202 {
		t.Fatal(raw)
	}
	inventoryID := env.Data.(map[string]any)["id"].(string)
	s.importPublisher = importPublishFunc(func(context.Context, string, string, appspec.ArtifactManifest, map[string]string, *appartifact.PublicImporter) (string, appartifact.PrepareReport, error) {
		return "", appartifact.PrepareReport{}, fmt.Errorf("put sema-artifacts-bucket/org: %w", appartifact.ErrStorageInventory)
	})
	if worked, err := s.runArtifactImport(t.Context()); err != nil || !worked {
		t.Fatal(worked, err)
	}
	code, env, raw = call(t, h, http.MethodGet, root+"/"+inventoryID, owner, nil)
	data := env.Data.(map[string]any)
	if code != 200 || data["failure_code"] != appartifact.ImportStorageInventory || data["failure_docs"] != "errors#"+appartifact.ImportStorageInventory ||
		!strings.Contains(data["failure_message"].(string), "reconciled") || strings.Contains(raw, "bucket") {
		t.Fatalf("inventory failure %d %s", code, raw)
	}
	// A wrong publisher identity cannot become successful.
	req.SourceRevision = "wrong-id-v4"
	code, env, raw = call(t, h, http.MethodPost, root, owner, req)
	if code != 202 {
		t.Fatal(raw)
	}
	wrongID := env.Data.(map[string]any)["id"].(string)
	s.importPublisher = importPublishFunc(func(context.Context, string, string, appspec.ArtifactManifest, map[string]string, *appartifact.PublicImporter) (string, appartifact.PrepareReport, error) {
		return "wrong", appartifact.PrepareReport{}, nil
	})
	if _, err := s.runArtifactImport(t.Context()); err != nil {
		t.Fatal(err)
	}
	code, env, raw = call(t, h, http.MethodGet, root+"/"+wrongID, owner, nil)
	if code != 200 || env.Data.(map[string]any)["state"] != "failed" {
		t.Fatal(raw)
	}
}

func TestImportFailureCode(t *testing.T) {
	for _, tc := range []struct {
		desc, artifact, code string
		errs                 []error
	}{
		{"success", "id", "", nil},
		{"wrong identity", "wrong", appartifact.ImportFailed, nil},
		{"source", "", appartifact.ImportSourceNotFound, []error{appartifact.ErrImportSourceNotFound}},
		{"lease lost", "", appartifact.ImportFailed, []error{nil, nil, context.Canceled}},
		{"quota then cancel", "", appartifact.ImportStorageQuota, []error{appartifact.ErrStorageQuota, nil, context.Canceled}},
	} {
		if got := importFailure(tc.artifact, "id", tc.errs...); got != tc.code {
			t.Errorf("%s: %q, want %q", tc.desc, got, tc.code)
		}
	}
}
