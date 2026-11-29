package appapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestPgExactImageRevisionAndRollback(t *testing.T) {
	ctx := t.Context()
	store := pilotTestStore(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(ctx, migrations+"0010_app_organizations.sql", migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql",
		migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql", migrations+"0025_local_startup_reports.sql", migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql",
		migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql",
		migrations+"0022_app_service_key_permissions.sql", migrations+"0024_app_revision_image_identity.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "release-owner", "release-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "Exact release")
	if err != nil {
		t.Fatal(err)
	}
	api, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	secretKey := bytes.Repeat([]byte{17}, 32)
	if err := api.EnableLocalOrganizations(secretKey); err != nil {
		t.Fatal(err)
	}
	handler := api.Handler()
	encode := func(value any) []byte {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	digest := func(raw []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(raw)) }
	const manifestType = "application/vnd.oci.image.manifest.v1+json"
	descriptor := func(raw []byte, media string) map[string]any {
		return map[string]any{"mediaType": media, "digest": digest(raw), "size": len(raw)}
	}
	fixture := func(arch, version string, indexed, ambiguous bool) (appspec.ImageProof, appspec.ResolvedImage) {
		config := encode(map[string]any{"os": "linux", "architecture": arch, "config": map[string]string{"WorkingDir": version}})
		large := version == "/baseline" || version == "/candidate"
		if large {
			// Large valid OCI documents can exceed the general request-body limit together.
			config = append(config, bytes.Repeat([]byte{' '}, 100<<10)...)
		}
		manifest := encode(map[string]any{
			"schemaVersion": 2, "mediaType": manifestType,
			"config": descriptor(config, "application/vnd.oci.image.config.v1+json"), "layers": []any{},
		})
		if large {
			manifest = append(manifest, bytes.Repeat([]byte{' '}, 100<<10)...)
		}
		pin := appspec.ResolvedImage{Reference: "registry.example/echo@" + digest(manifest), ConfigDigest: digest(config), Platform: "linux/amd64"}
		if !indexed {
			return appspec.ImageProof{Root: manifest, Config: config}, pin
		}
		child := descriptor(manifest, manifestType)
		child["platform"] = map[string]string{"os": "linux", "architecture": "amd64"}
		other := descriptor([]byte(`{"schemaVersion":2}`), manifestType)
		otherArch := "arm64"
		if ambiguous {
			otherArch = "amd64"
		}
		other["platform"] = map[string]string{"os": "linux", "architecture": otherArch}
		index := encode(map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": []any{other, child}})
		return appspec.ImageProof{Root: index, Manifest: manifest, Config: config}, pin
	}
	spec, err := appspec.Parse(echoSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	body := func(proof appspec.ImageProof) map[string]any {
		updated := spec
		updated.Image = "registry.example/echo@" + digest(proof.Root)
		return map[string]any{"spec": updated, "image_proof": proof}
	}
	root := "/v1/orgs/" + org.ID + "/apps/echo"
	request := func(method, path, key string, payload any, want int, dst any) {
		t.Helper()
		r := httptest.NewRequest(method, path, bytes.NewReader(encode(payload))).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+owner)
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, r)
		if res.Code != want {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, res.Code, want, res.Body.String())
		}
		if dst != nil {
			var result struct{ Data json.RawMessage }
			if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(result.Data, dst); err != nil {
				t.Fatal(err)
			}
		}
	}
	wrongArch, _ := fixture("arm64", "/wrong", true, false)
	ambiguous, _ := fixture("amd64", "/ambiguous", true, true)
	corruptConfig, _ := fixture("amd64", "/corrupt", false, false)
	corruptConfig.Config = append(corruptConfig.Config, ' ')
	badChild, _ := fixture("amd64", "/corrupt", true, false)
	badChild.Manifest = append(badChild.Manifest, ' ')
	for _, bad := range []appspec.ImageProof{wrongArch, ambiguous, corruptConfig, badChild} {
		request(http.MethodPut, root, "", body(bad), http.StatusBadRequest, nil)
	}
	baselineProof, baselinePin := fixture("amd64", "/baseline", true, false)
	wrongRoot := body(baselineProof)
	wrongRoot["spec"] = spec
	request(http.MethodPut, root, "", wrongRoot, http.StatusBadRequest, nil)
	artifactSpec := body(baselineProof)["spec"].(appspec.Spec)
	artifactSpec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{
		Path: "weights.bin", Size: 1, SHA256: "sha256:" + strings.Repeat("a", 64),
	}}}
	request(http.MethodPut, root, "", map[string]any{"spec": artifactSpec}, http.StatusBadRequest, nil)
	withArtifact := body(baselineProof)
	withArtifact["spec"] = artifactSpec
	var baseline appdir.OrgApp
	request(http.MethodPut, root, "", withArtifact, http.StatusOK, &baseline)
	if baseline.ResolvedImage == nil || *baseline.ResolvedImage != baselinePin {
		t.Fatalf("initial revision did not persist exact image identity: %+v", baseline.ResolvedImage)
	}
	candidateProof, candidatePin := fixture("amd64", "/candidate", true, false)
	var pinnedSecret appdir.OrgSecretVersion
	request(http.MethodPost, "/v1/orgs/"+org.ID+"/secrets/echo-token/versions", "", map[string]string{"app": "echo", "value": "fixture"}, http.StatusCreated, &pinnedSecret)
	candidateBody := body(candidateProof)
	candidateBody["secret_versions"] = []string{pinnedSecret.ID}
	var candidate, repeated appdir.OrgDeployment
	request(http.MethodPost, root+"/deployments", "candidate", candidateBody, http.StatusAccepted, &candidate)
	request(http.MethodPost, root+"/deployments", "candidate", candidateBody, http.StatusAccepted, &repeated)
	if repeated.ID != candidate.ID || repeated.RevisionID != candidate.RevisionID {
		t.Fatal("exact image staging retry changed the operation or revision")
	}
	unverified := body(candidateProof)
	delete(unverified, "image_proof")
	request(http.MethodPost, root+"/deployments", "candidate", unverified, http.StatusConflict, nil)
	var revision appdir.OrgRevision
	request(http.MethodGet, root+"/revisions/"+candidate.RevisionID, "", nil, http.StatusOK, &revision)
	if revision.ResolvedImage == nil || *revision.ResolvedImage != candidatePin {
		t.Fatalf("revision read lost exact image identity: %+v", revision.ResolvedImage)
	}

	worker, err := store.Join(ctx, appdir.KindAgent, "release-worker", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dir := appdir.LocalRolloutDirectory{Store: store, App: "echo"}
	for i, want := range []appspec.ResolvedImage{baselinePin, candidatePin} {
		rec, replica, ok, err := dir.ClaimSlot(ctx, worker, appdir.SlotClaim{ReplicaID: fmt.Sprintf("exact-%d", i), Host: "127.0.0.1", Port: 9876 + i})
		if err != nil || !ok || rec.ResolvedImage == nil || *rec.ResolvedImage != want {
			t.Fatalf("local worker claim %d lost exact image identity: %+v %t %v", i, rec.ResolvedImage, ok, err)
		}
		if err := dir.Transition(ctx, worker, replica.ID, appdir.StateStarting, appdir.StateReady); err != nil {
			t.Fatal(err)
		}
	}
	request(http.MethodPost, root+"/deployments/"+candidate.ID+"/promote", "", nil, http.StatusOK, nil)
	if err := dir.Transition(ctx, worker, "exact-1", appdir.StateReady, appdir.StateDraining); err != nil {
		t.Fatal(err)
	}
	if err := dir.Transition(ctx, worker, "exact-1", appdir.StateDraining, appdir.StateRecycling); err != nil {
		t.Fatal(err)
	}
	values, err := dir.LoadReplicaRuntimeSecrets(ctx, worker, "exact-1", secretKey)
	if err != nil || len(values) != 1 || values[0].Name != "echo-token" || !bytes.Equal(values[0].Value, []byte("fixture")) {
		t.Fatalf("recycling claim could not load its exact secret: %v", err)
	}
	appsecret.ClearRuntimeSecrets(values)
	stale := worker
	stale.Epoch++
	if _, err := dir.LoadReplicaRuntimeSecrets(ctx, stale, "exact-1", secretKey); !errors.Is(err, appdir.ErrFenced) {
		t.Fatalf("wrong agent epoch reached a pinned secret: %v", err)
	}
	request(http.MethodPost, root+"/secret-versions/"+pinnedSecret.ID+"/disable", "", nil, http.StatusOK, nil)
	if _, err := dir.LoadReplicaRuntimeSecrets(ctx, worker, "exact-1", secretKey); !errors.Is(err, appdir.ErrRevisionSecretsUnavailable) {
		t.Fatalf("recycle delivered a disabled version: %v", err)
	}
	var rollback appdir.OrgDeployment
	request(http.MethodPost, root+"/revisions/"+baseline.ActiveRevision+"/rollback", "rollback", nil, http.StatusAccepted, &rollback)
	request(http.MethodGet, root+"/revisions/"+rollback.RevisionID, "", nil, http.StatusOK, &revision)
	if rollback.RevisionID == baseline.ActiveRevision || revision.ResolvedImage == nil || *revision.ResolvedImage != baselinePin {
		t.Fatalf("rollback lost historical exact image identity: %+v", revision)
	}
	if revision.Artifacts == nil || revision.Artifacts.MountPath != artifactSpec.Artifacts.MountPath || len(revision.Artifacts.Files) != 1 || revision.Artifacts.Files[0] != artifactSpec.Artifacts.Files[0] {
		t.Fatalf("rollback lost the historical artifact manifest: %+v", revision.Artifacts)
	}
}
