package appapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/buildworker"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type supervisorExecutor struct{ starts, stops atomic.Int32 }

func (e *supervisorExecutor) Start(_ context.Context, _ appdir.BuildJob, id string) (appdir.BuildExecutionObservation, error) {
	e.starts.Add(1)
	return appdir.BuildExecutionObservation{AttemptID: id, State: "running", Handle: id}, nil
}
func (e *supervisorExecutor) Inspect(_ context.Context, id string) (appdir.BuildExecutionObservation, error) {
	return appdir.BuildExecutionObservation{AttemptID: id, State: "running", Handle: id}, nil
}
func (e *supervisorExecutor) Stop(_ context.Context, id string) (appdir.BuildExecutionObservation, error) {
	e.stops.Add(1)
	return appdir.BuildExecutionObservation{AttemptID: id, State: "stopped", Handle: id}, nil
}

type supervisorGuest func(context.Context, appdir.BuildJob, appdir.BuildExecution, buildworker.Transfer, io.Writer) error

func (g supervisorGuest) Run(ctx context.Context, j appdir.BuildJob, e appdir.BuildExecution, t buildworker.Transfer, w io.Writer) error {
	return g(ctx, j, e, t, w)
}

// This is a real directory/HTTP/registry supervisor test. The default guest is a
// fixture exporter; explicit BuildKit inputs also exercise the real build client.
func TestPgAutomaticBuildSupervisor(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "supervisor-owner", "supervisor@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "supervisor")
	if err != nil {
		t.Fatal(err)
	}
	foreign, _, err := store.IssueLocalIdentity(ctx, "supervisor-other", "other@example.test")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.CreateOrganization(ctx, foreign, "other")
	if err != nil {
		t.Fatal(err)
	}
	project, root := t.TempDir(), t.TempDir()
	os.Chmod(root, 0o700)
	os.WriteFile(filepath.Join(project, "Dockerfile"), []byte("FROM scratch\nCOPY Dockerfile /source\n"), 0o600)
	source, err := buildsource.Capture(ctx, project, "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	var packed bytes.Buffer
	digest, err := source.WriteArchive(ctx, &packed)
	if err != nil {
		t.Fatal(err)
	}
	registryServer := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer registryServer.Close()
	layout := appregistry.Layout{Registry: strings.TrimPrefix(registryServer.URL, "http://"), Prefix: "sema"}
	issuer, err := appregistry.NewStaticIssuer(layout, "fixture", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	api, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	executor := &supervisorExecutor{}
	for _, enable := range []func() error{
		func() error { return api.EnableLocalOrganizations(bytes.Repeat([]byte{19}, 32)) }, api.EnableLocalManagedDeployments,
		func() error { return api.EnableLocalBuildSourceUploads(root) }, func() error { return api.EnableLocalBuildExecutor(executor) },
		func() error { return api.EnableRegistryPush(issuer, layout) }, api.EnableLocalBuildTransfers,
	} {
		if err := enable(); err != nil {
			t.Fatal(err)
		}
	}
	endpoint := httptest.NewServer(api.Handler())
	defer endpoint.Close()
	transfer := httptest.NewServer(api.BuildTransferHandler())
	defer transfer.Close()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	export, _, _ := publicationArchive(t)
	var mode atomic.Int32
	entered := make(chan struct{}, 4)
	guest := supervisorGuest(func(ctx context.Context, job appdir.BuildJob, _ appdir.BuildExecution, grant buildworker.Transfer, w io.Writer) error {
		entered <- struct{}{}
		if _, err := w.Write([]byte("build fixture output\n")); err != nil {
			return err
		}
		switch mode.Load() {
		case 1:
			return errors.New("Dockerfile failed")
		case 2:
			<-ctx.Done()
			return ctx.Err()
		}
		if os.Getenv("SEMA_TEST_BUILDCTL") != "" {
			_, err := buildworker.BuildAndUpload(ctx, grant, buildworker.Request{Buildctl: os.Getenv("SEMA_TEST_BUILDCTL"), BuildctlSHA256: os.Getenv("SEMA_TEST_BUILDCTL_SHA256"), Socket: os.Getenv("SEMA_TEST_BUILDKIT_SOCKET")}, root, w)
			return err
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, grant.URL+"/output", bytes.NewReader(export))
		req.Header.Set("Authorization", "Bearer "+grant.OutputToken)
		req.Header.Set("X-Archive-SHA256", fmt.Sprintf("sha256:%x", sha256.Sum256(export)))
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusCreated {
			return fmt.Errorf("export status %d", response.StatusCode)
		}
		return errors.New("lost guest acknowledgement") // trusted stored bytes still win
	})
	background, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if err := api.RunBuildSupervisor(background, guest, transfer.URL); err != nil {
			t.Error(err)
		}
	}()
	defer func() { stop(); <-stopped }()
	submit := func(key string) appdir.OrgManagedDeployment {
		op, err := store.RegisterBuildSource(ctx, owner, org.ID, "echo", key, appdir.BuildSourceRequest{Source: source.Manifest(), Spec: echoSpec(t)})
		if err != nil {
			t.Fatal(err)
		}
		upload, err := store.BeginBuildSourceUpload(ctx, owner, org.ID, "echo", op.ID, appdir.BuildSourceUploadRequest{ArchiveSHA256: digest, ArchiveBytes: int64(packed.Len())})
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, endpoint.URL+"/v1/build-source-uploads/"+upload.ID, bytes.NewReader(packed.Bytes()))
		req.Header.Set("Authorization", "Bearer "+upload.Token)
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(response.Body)
			t.Fatalf("source upload: %d %s", response.StatusCode, raw)
		}
		return op
	}
	wait := func(check func() bool) {
		t.Helper()
		for ctx.Err() == nil {
			if check() {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("supervisor condition timed out")
	}
	first := submit("automatic-first")
	var complete appdir.OrgManagedDeployment
	wait(func() bool {
		complete, err = store.ManagedDeployment(ctx, owner, org.ID, "echo", first.ID)
		return err == nil && complete.RevisionID != ""
	})
	wait(func() bool {
		var state string
		_ = db.QueryRow(ctx, "SELECT state FROM app_build_jobs WHERE operation_id=$1", first.ID).Scan(&state)
		return state == "stopped"
	})
	if executor.starts.Load() != 1 || executor.stops.Load() < 1 || complete.Image == "" {
		t.Fatal("automatic publication/cleanup missing", complete)
	}
	logs, err := store.ManagedBuildLogs(ctx, owner, org.ID, "echo", first.ID, -1)
	if err != nil || len(logs) == 0 || string(logs[0].Content) != "build fixture output\n" {
		t.Fatal("durable log missing", logs, err)
	}
	replay, err := store.ManagedBuildLogs(ctx, owner, org.ID, "echo", first.ID, logs[len(logs)-1].Sequence)
	if err != nil || len(replay) != 0 {
		t.Fatal("log replay duplicated data", err)
	}
	if _, err := store.ManagedBuildLogs(ctx, foreign, org.ID, "echo", first.ID, -1); err == nil {
		t.Fatal("foreign user read build logs")
	}
	// Retire the readiness parent before testing a fresh failed build.
	if _, err := db.Exec(ctx, "UPDATE app_managed_deployments SET state='failed',reason='test_readiness_done' WHERE operation_id=$1", first.ID); err != nil {
		t.Fatal(err)
	}
	mode.Store(1)
	failed := submit("automatic-failure")
	wait(func() bool {
		op, err := store.ManagedDeployment(ctx, owner, org.ID, "echo", failed.ID)
		return err == nil && op.State == "failed" && op.Reason == "build_failed"
	})
	wait(func() bool {
		var state string
		_ = db.QueryRow(ctx, "SELECT state FROM app_build_jobs WHERE operation_id=$1", failed.ID).Scan(&state)
		return state == "stopped"
	})
	mode.Store(2)
	cancelled := submit("automatic-cancel")
	// Clear entries from the two preceding commands, then wait for this guest.
	<-entered
	<-entered
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := store.CancelManagedDeployment(ctx, owner, org.ID, "echo", cancelled.ID); err != nil {
		t.Fatal(err)
	}
	wait(func() bool {
		var state string
		_ = db.QueryRow(ctx, "SELECT state FROM app_build_jobs WHERE operation_id=$1", cancelled.ID).Scan(&state)
		return state == "stopped"
	})
	if executor.starts.Load() != 3 {
		t.Fatal("supervisor launched duplicate attempts", executor.starts.Load())
	}
}
