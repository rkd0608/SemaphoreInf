package appapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/semaphoreinf/platform/pkg/appartifact"
)

// A staged (or deployed) spec whose manifest pins an imported or uploaded bundle needs no
// artifact_id: the API resolves the manifest's own bundle and verifies it like a named one.
// Before, such a request was refused with "artifact ID does not match the spec manifest". A named
// ID that is not the manifest's bundle is still refused.
func TestPgStageResolvesTheManifestArtifact(t *testing.T) {
	store := pilotTestStore(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql", migrations+"0011_app_deployment_revisions.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(t.Context(), "stage-owner", "stage@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(t.Context(), owner, "stages")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLocalOrganizations(bytes.Repeat([]byte{23}, 32)); err != nil {
		t.Fatal(err)
	}
	// The object store has no reachable bucket, so verifying any bundle fails: the point is
	// which check refuses the request.
	if s.objects, err = appartifact.NewObjectStore(s3.New(s3.Options{Region: "eu-north-1", BaseEndpoint: aws.String("http://127.0.0.1:1")}), "unreachable-fixture"); err != nil {
		t.Fatal(err)
	}
	spec, proof := preparedEchoSpec(t, []byte("weights"))
	id, err := spec.Artifacts.Digest()
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	stage := func(body map[string]any) (int, string) {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/orgs/"+org.ID+"/apps/"+spec.Name+"/deployments", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+owner)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "stage-resolve")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	for name, tc := range map[string]struct {
		artifact string
		code     int
		reason   string
	}{
		"no artifact ID resolves the manifest's bundle": {"", http.StatusConflict, "exact artifact bundle is unavailable"},
		"the manifest's own ID is verified":             {id, http.StatusConflict, "exact artifact bundle is unavailable"},
		"another bundle is refused":                     {strings.Repeat("b", 64), http.StatusBadRequest, "artifact ID does not match the spec manifest"},
	} {
		t.Run(name, func(t *testing.T) {
			body := map[string]any{"spec": spec, "image_proof": proof}
			if tc.artifact != "" {
				body["artifact_id"] = tc.artifact
			}
			code, raw := stage(body)
			if code != tc.code || !strings.Contains(raw, tc.reason) {
				t.Fatalf("stage = %d %s, want %d %q", code, raw, tc.code, tc.reason)
			}
		})
	}
}
