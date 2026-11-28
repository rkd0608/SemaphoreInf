package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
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

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// TestPgDockerDeployBuildsIntoThePlatformRegistry is ADR-118 end to end on this machine:
// `sema-app deploy` in a project with a Dockerfile and no registry flag asks the real API for a
// push credential, builds with BuildKit, pushes into a password-protected registry with that
// credential held in memory, pins the digest into app.json, and deploys it. The API accepts the
// organization's own platform image. The Docker configuration is never written.
func TestPgDockerDeployBuildsIntoThePlatformRegistry(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" || os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_PG and SEMA_TEST_DOCKER=1 to build and push with Docker")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	schema := fmt.Sprintf("deploy_registry_%d", time.Now().UnixNano())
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
	owner, _, err := store.IssueLocalIdentity(ctx, "registry-e2e", "registry-e2e@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "Registry e2e")
	if err != nil {
		t.Fatal(err)
	}

	// A password-protected OCI registry on loopback stands in for the platform registry.
	var pushes atomic.Int32
	inner := registry.New()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reg := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "push-user" || pass != "push-pass" {
			w.Header().Set("WWW-Authenticate", `Basic realm="sema"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/") {
			pushes.Add(1)
		}
		inner.ServeHTTP(w, r)
	}))
	reg.Listener = listener
	reg.Start()
	defer reg.Close()
	host := listener.Addr().String()

	api, err := appapi.New(store, strings.Repeat("a", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	layout := appregistry.Layout{Registry: host, Prefix: "sema"}
	issuer, err := appregistry.NewStaticIssuer(layout, "push-user", "push-pass")
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableRegistryPush(issuer, layout); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	defer server.Close()

	project := t.TempDir()
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.Name = "built-echo"
	spec.Image = "placeholder.invalid/built-echo:dev" // unpinned: deploy must build
	raw, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"app.json":   string(raw),
		"Dockerfile": "FROM scratch\nCOPY hello.txt /hello.txt\n",
		"hello.txt":  fmt.Sprintf("built %d\n", time.Now().UnixNano()),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(project, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	home, _ := os.UserHomeDir()
	dockerConfig := filepath.Join(home, ".docker", "config.json")
	before, _ := os.ReadFile(dockerConfig)

	t.Chdir(project)
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", owner)
	t.Setenv("SEMA_ORG", org.ID)
	t.Setenv("SEMA_REGISTRY", "")
	var out bytes.Buffer
	err = runDeploy([]string{"--timeout", "2s"}, &out)
	if err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("err = %v, want the deploy left running (no worker here)\n%s", err, out.String())
	}
	if pushes.Load() == 0 {
		t.Fatalf("nothing was pushed to the platform registry\n%s", out.String())
	}
	pinned, err := appspec.Load(filepath.Join(project, "app.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := host + "/sema/" + org.ID + "/built-echo@sha256:"
	if !strings.HasPrefix(pinned.Image, wantPrefix) {
		t.Fatalf("app.json image = %q, want %s…", pinned.Image, wantPrefix)
	}
	app, err := store.OrgApp(ctx, owner, org.ID, "built-echo")
	if err != nil {
		t.Fatalf("the built image was not deployed: %v", err)
	}
	if app.ResolvedImage == nil || app.ResolvedImage.Reference != pinned.Image || app.ResolvedImage.Platform != appspec.ExactImagePlatform {
		t.Fatalf("resolved image = %+v, want %s", app.ResolvedImage, pinned.Image)
	}
	proof, err := os.ReadFile(filepath.Join(project, "image-proof.json"))
	if err != nil || len(proof) == 0 {
		t.Fatalf("image proof not saved: %v", err)
	}
	after, _ := os.ReadFile(dockerConfig)
	if !bytes.Equal(before, after) {
		t.Fatal("deploy changed the Docker configuration")
	}
	if strings.Contains(out.String(), "push-pass") {
		t.Fatal("the push credential appeared in the output")
	}
}
