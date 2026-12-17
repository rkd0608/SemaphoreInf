package appapi

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// A revision deployed without a hosted build (uploaded or imported weights) is prepared by the
// API on its own: no operator job, no build service. A revision that can never be prepared
// stops after its attempts and says why in app status instead of waiting forever.
func TestPgAPIPreparesDeployedWeightsWithoutAnOperator(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newHostedArtifactFixture(t, ctx)
	if err := f.store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	payload := []byte("weights deployed without a build")
	deploy := func(name string, payload []byte) (appspec.Spec, string) {
		t.Helper()
		spec, proof := preparedEchoSpec(t, payload)
		spec.Name = name
		f.uploadArtifact(spec.Name, *spec.Artifacts, payload)
		raw, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := spec.Digest()
		if err != nil {
			t.Fatal(err)
		}
		app, err := f.store.DeployOrgAppWithImageProof(ctx, f.owner, f.org.ID, spec.Name, raw, digest, nil, &proof)
		if err != nil {
			t.Fatal(err)
		}
		return spec, app.ActiveRevision
	}
	small, smallRevision := deploy("weights-small", payload)
	large, largeRevision := deploy("weights-large", make([]byte, 4096))

	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	// The limit fits the small revision and refuses the large one for good.
	if err := f.server.EnableArtifactPreparations(root, 1024); err != nil {
		t.Fatal(err)
	}
	previous := autoPreparationTick
	autoPreparationTick = 50 * time.Millisecond
	defer func() { autoPreparationTick = previous }()
	run, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { defer close(stopped); f.server.RunArtifactPreparations(run) }()
	defer func() { stop(); <-stopped }()

	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	status := func(app string) appdir.AppRevisionRuntime {
		t.Helper()
		view, err := f.store.OrgAppRuntimeStatus(ctx, f.owner, f.org.ID, app)
		if err != nil || view.Runtime == nil {
			t.Fatal(err)
		}
		runtime := view.Runtime
		if len(runtime.Revisions) != 1 {
			t.Fatalf("%s: %d revisions", app, len(runtime.Revisions))
		}
		return runtime.Revisions[0]
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		smallState, largeState := status(small.Name), status(large.Name)
		if smallState.Preparation == "prepared" && largeState.Preparation == "failed" {
			if smallState.PreparationFailure != "" {
				t.Fatalf("prepared revision reports a failure: %q", smallState.PreparationFailure)
			}
			if largeState.PreparationFailure != "preparation_input" {
				t.Fatalf("failed revision reason %q", largeState.PreparationFailure)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("small %+v large %+v", smallState, largeState)
		}
		time.Sleep(100 * time.Millisecond)
	}
	var attempts int
	var prepared bool
	if err := db.QueryRow(ctx, `SELECT attempts,prepared_at IS NOT NULL FROM app_org_artifact_preparation WHERE org_id=$1 AND app=$2 AND revision_id=$3`,
		f.org.ID, small.Name, smallRevision).Scan(&attempts, &prepared); err != nil || !prepared || attempts != 0 {
		t.Fatalf("small receipt: attempts=%d prepared=%v %v", attempts, prepared, err)
	}
	if err := db.QueryRow(ctx, `SELECT attempts FROM app_org_artifact_preparation WHERE org_id=$1 AND app=$2 AND revision_id=$3`,
		f.org.ID, large.Name, largeRevision).Scan(&attempts); err != nil || attempts != appdir.MaxArtifactPreparationAttempts {
		t.Fatalf("large attempts=%d %v", attempts, err)
	}
	// A failed revision is not scanned again, and scratch is left empty.
	pending, err := f.store.PendingArtifactPreparations(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after the outcome: %+v %v", pending, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("scratch left behind: %d entries %v", len(entries), err)
	}
}
