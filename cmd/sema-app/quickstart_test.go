package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

const quickstartPath = "../../docs/quickstart.md"

// quickstartCommands are the command lines of docs/quickstart.md, in order, from its ```bash
// blocks. Plan 26 J6: the quickstart is a test, so the doc cannot drift from the CLI.
func quickstartCommands(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(quickstartPath)
	if err != nil {
		t.Fatal(err)
	}
	var commands []string
	inBlock := false
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "```bash"):
			inBlock = true
		case strings.HasPrefix(line, "```"):
			inBlock = false
		case inBlock && strings.TrimSpace(line) != "":
			commands = append(commands, strings.TrimSpace(line))
		}
	}
	return commands
}

// quickstartSteps says how the end-to-end test runs each documented command. Every command in
// the doc must appear here, so a changed doc needs a changed test.
var quickstartSteps = map[string]string{
	"curl -fsSL https://<download-origin>/install | bash": "install",
	"sema-app doctor":                 "literal",
	"sema-app auth login":             "ci-key", // browser sign-in; the doc's CI path (SEMA_API_KEY) stands in
	"sema-app org create --name NAME": "ci-key", // first sign-in; the CI organization (SEMA_ORG) stands in
	"sema-app org use ORG_ID":         "ci-key", // needs a hosted HTTPS origin; SEMA_ORG stands in
	"sema-app init my-app":            "literal",
	"cd my-app":                       "cd",
	"sema-app run":                    "run",
	"./client.sh":                     "client",
	"sema-app deploy":                 "literal",
	"sema-app artifact import-status --job IMPORT_JOB_ID": "import-status",
	"sema-app artifact import-cancel --job IMPORT_JOB_ID": "import-cancel",
	"sema-app connect --message \"hello\"":                "connect",
	"sema-app app status":                                 "literal",
	"sema-app app logs --follow":                          "follow",
	"sema-app app usage":                                  "literal",
	"sema-app app delete":                                 "literal",
	"sema-app session grant --output json":                "grant",
}

func TestQuickstartCommandsAreAllCovered(t *testing.T) {
	commands := quickstartCommands(t)
	if len(commands) < 10 {
		t.Fatalf("found only %d commands in the quickstart", len(commands))
	}
	for _, command := range commands {
		if _, ok := quickstartSteps[command]; !ok {
			t.Errorf("the quickstart has a command the test does not run: %q (add it to quickstartSteps)", command)
		}
	}
	documented := map[string]bool{}
	for _, c := range commands {
		documented[c] = true
	}
	for command := range quickstartSteps {
		if !documented[command] {
			t.Errorf("quickstartSteps lists %q, which the quickstart no longer has", command)
		}
	}
	// Every sema-app command the doc uses must exist in this CLI.
	for _, command := range commands {
		fields := strings.Fields(command)
		if len(fields) < 2 || fields[0] != "sema-app" {
			continue
		}
		c := lookupCLICommand(fields[1])
		if c == nil {
			t.Errorf("%q: no sema-app %s command", command, fields[1])
			continue
		}
		if c.actions != "" && (len(fields) < 3 || !strings.Contains(" "+c.actions+" ", " "+fields[2]+" ")) {
			t.Errorf("%q: %s has no such action", command, fields[1])
		}
	}
}

// TestPgDockerQuickstartEndToEnd runs docs/quickstart.md's commands in order with a real
// installed sema-app process against the real API, PostgreSQL, a password-protected platform
// registry and a real gateway. A stand-in worker serves the deployed app's slot (a WebSocket
// echo) and stops it when the app is deleted; a real worker run is the user's rehearsal (J7).
func TestPgDockerQuickstartEndToEnd(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" || os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_PG and SEMA_TEST_DOCKER=1 to run the quickstart end to end")
	}
	for _, port := range []int{8080, 8097, 8765} {
		if l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port)); err != nil {
			t.Skipf("sema-app run needs 127.0.0.1:%d free: %v", port, err)
		} else {
			_ = l.Close()
		}
	}
	ctx := t.Context()
	env := newQuickstartEnv(t, dsn)
	home := t.TempDir()
	workdir := t.TempDir()
	cwd := workdir
	var importJob appdir.ArtifactImport
	sh := func(step, command string, extraEnv ...string) string {
		t.Helper()
		stepCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(stepCtx, "/bin/sh", "-c", command)
		cmd.Dir = cwd
		cmd.Env = append(env.processEnv(home), extraEnv...)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("quickstart step %q (%s) failed: %v\n%s", step, command, err, out.String())
		}
		return out.String()
	}

	// Reference commands (after the journey's delete in the doc) need the app live, so they run
	// just before the delete.
	ordered := quickstartCommands(t)
	for i, command := range ordered {
		if quickstartSteps[command] == "grant" {
			for j, c := range ordered[:i] {
				if c == "sema-app app delete" {
					ordered = append(append(append([]string{}, ordered[:j]...), command), append(ordered[j:i], ordered[i+1:]...)...)
					break
				}
			}
		}
	}
	for _, command := range ordered {
		step := quickstartSteps[command]
		t.Logf("step %-8s %s", step, command)
		switch step {
		case "install":
			origin := env.releaseOrigin(t)
			out := sh(command, strings.ReplaceAll(command, "https://<download-origin>", origin), "SEMA_DOWNLOAD_URL="+origin)
			if !strings.Contains(out, "sema-app auth login") {
				t.Fatalf("install did not say what to do next:\n%s", out)
			}
		case "ci-key":
			// SEMA_API_KEY and SEMA_ORG are already in the environment, as for CI.
		case "cd":
			cwd = filepath.Join(cwd, strings.TrimPrefix(command, "cd "))
		case "literal":
			out := sh(command, command)
			if command == "sema-app app delete" && !strings.Contains(out, "Deleted my-app") {
				t.Fatalf("delete did not confirm retirement:\n%s", out)
			}
			if command == "sema-app deploy" && !strings.Contains(out, "my-app is live") {
				t.Fatalf("deploy did not reach live:\n%s", out)
			}
			if command == "sema-app deploy" {
				reports, err := filepath.Glob(filepath.Join(cwd, ".sema", "deployments", "*.json"))
				if err != nil || len(reports) != 1 {
					t.Fatalf("deployment reports = %v: %v", reports, err)
				}
				raw, err := os.ReadFile(reports[0])
				if err != nil {
					t.Fatal(err)
				}
				var report deployTrace
				if err := json.Unmarshal(raw, &report); err != nil || report.Outcome != "ready" ||
					report.ReadySeconds == nil || report.Revision == "" {
					t.Fatalf("installed CLI deployment report = %s: %v", raw, err)
				}
				phases := map[string]bool{}
				for _, phase := range report.Phases {
					phases[phase.Name] = phase.Outcome == "complete" && phase.Seconds != nil
				}
				for _, phase := range []string{"validation", "image_build", "image_publish", "api_deploy", "wait_for_ready"} {
					if !phases[phase] {
						t.Fatalf("missing completed phase %s: %s", phase, raw)
					}
				}
			}
		case "run":
			env.devRun(t, cwd, home, command)
		case "import-status", "import-cancel":
			want := "queued"
			if step == "import-status" {
				importJob = env.queueImport(t, "my-app")
			} else {
				want = "cancelled"
			}
			out := sh(command, strings.ReplaceAll(command, "IMPORT_JOB_ID", importJob.ID))
			var observed appdir.ArtifactImport
			if err := json.Unmarshal([]byte(out), &observed); err != nil ||
				observed.ID != importJob.ID || observed.Organization != env.org ||
				observed.App != importJob.App || observed.State != want {
				t.Fatalf("import job %s: expected %s, got %s (%v)", importJob.ID, want, out, err)
			}
			if want == "cancelled" {
				stored, err := env.store.OrgArtifactImport(ctx, env.owner, env.org, importJob.App, importJob.ID, false)
				if err != nil || stored.State != want {
					t.Fatalf("stored import state = %q, want %q (%v)", stored.State, want, err)
				}
			}
		case "client":
			if !env.devRunning() {
				t.Fatal("./client.sh needs sema-app run")
			}
			out := sh(command, command+" --timeout 90s")
			if !strings.Contains(out, `"status":"pass"`) {
				t.Fatalf("client did not pass:\n%s", out)
			}
			env.stopDevRun(t)
		case "connect":
			out := sh(command, command)
			if !strings.Contains(out, "hello") || !strings.Contains(out, "first output") {
				t.Fatalf("connect output:\n%s", out)
			}
		case "follow":
			env.followBriefly(t, cwd, home, command)
		case "grant":
			// The doc's backend path: an app-scoped sessions:mint key mints the grant.
			key := env.sessionKey(t, "my-app")
			out := sh(command, command, "SEMA_API_KEY="+key)
			var grant struct {
				Data struct {
					Token string `json:"token"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(out), &grant); err != nil || !strings.HasPrefix(grant.Data.Token, "sg_") {
				t.Fatalf("grant output was not a grant (%v)", err)
			}
		default:
			t.Fatalf("no runner for step %q", step)
		}
	}
	env.assertRetired(t, "my-app")
}

// quickstartEnv is the local platform the quickstart runs against.
type quickstartEnv struct {
	store    *appdir.Store
	conn     *pgx.Conn
	schema   string
	owner    string
	org      string
	api      *httptest.Server
	gateway  *httptest.Server
	registry *httptest.Server
	bin      string
	devCmd   *exec.Cmd
	devLog   *bytes.Buffer
}

func newQuickstartEnv(t *testing.T, dsn string) *quickstartEnv {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	schema := fmt.Sprintf("quickstart_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	store, err := appdir.Open(ctx, dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	migrations := strings.Split(defaultAppMigrations, ",")
	for i, path := range migrations {
		migrations[i] = filepath.Join("../..", path)
	}
	if err := store.Migrate(ctx, migrations...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "quickstart", "quickstart@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "Quickstart")
	if err != nil {
		t.Fatal(err)
	}
	inner := registry.New()
	regListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reg := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "push" || pass != "push-pass" {
			w.Header().Set("WWW-Authenticate", `Basic realm="sema"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	reg.Listener = regListener
	reg.Start()
	t.Cleanup(reg.Close)
	api, err := appapi.New(store, strings.Repeat("a", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	layout := appregistry.Layout{Registry: regListener.Addr().String(), Prefix: "sema"}
	issuer, err := appregistry.NewStaticIssuer(layout, "push", "push-pass")
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableRegistryPush(issuer, layout); err != nil {
		t.Fatal(err)
	}
	apiServer := httptest.NewServer(quickstartImportRoutes(api.Handler(), store))
	t.Cleanup(apiServer.Close)
	sweep, stopSweep := context.WithCancel(context.Background())
	t.Cleanup(stopSweep)
	go api.RunSweeper(sweep, 2*time.Second) // as sema-app api runs it
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{Store: store, ID: "quickstart-gateway", TTL: time.Minute, SessionGrants: true})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Authenticator: authority, GrantAuthority: authority})
	if err != nil {
		t.Fatal(err)
	}
	gatewayServer := httptest.NewServer(proxy)
	t.Cleanup(gatewayServer.Close)
	env := &quickstartEnv{store: store, conn: conn, schema: schema, owner: owner, org: org.ID, api: apiServer, gateway: gatewayServer, registry: reg}
	env.startStandInWorker(t, "my-app")
	return env
}

// The local rollout API uses the stand-in worker. The hosted import routes are
// covered by the API tests, so bridge just the CLI's job operations to the same
// durable store without a publisher or a remote source in this fixture.
func quickstartImportRoutes(api http.Handler, store *appdir.Store) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", api)
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		mux.HandleFunc(method+" /v1/orgs/{org}/apps/{app}/artifact-imports/{job}", func(w http.ResponseWriter, r *http.Request) {
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			job, err := store.OrgArtifactImport(r.Context(), token, r.PathValue("org"), r.PathValue("app"), r.PathValue("job"), r.Method == http.MethodDelete)
			if err != nil {
				http.Error(w, "fixture import job unavailable", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": job})
		})
	}
	return mux
}

func (e *quickstartEnv) queueImport(t *testing.T, app string) appdir.ArtifactImport {
	t.Helper()
	job, err := e.store.CreateArtifactImport(t.Context(), e.owner, e.org, app, appdir.ArtifactImportRequest{
		Manifest: appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
			{Path: "weights/model.bin", Size: 4, SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("data")))},
		}},
		Sources:        map[string]string{"weights/model.bin": "https://models.example/releases/123/model.bin"},
		SourceRevision: "release-123",
	})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func (e *quickstartEnv) processEnv(home string) []string {
	path := filepath.Join(home, ".local", "bin") + ":/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	return []string{
		"HOME=" + home, "PATH=" + path, "SHELL=/bin/zsh", "SEMA_CONFIG_DIR=" + filepath.Join(home, "config"),
		"SEMA_API_URL=" + e.api.URL, "SEMA_API_KEY=" + e.owner, "SEMA_ORG=" + e.org, "SEMA_GATEWAY_URL=" + e.gateway.URL,
		"DOCKER_CONFIG=" + dockerConfigDir(),
	}
}

func dockerConfigDir() string {
	if dir := os.Getenv("DOCKER_CONFIG"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".docker")
}

// releaseOrigin serves this test's build of sema-app in the install script's origin layout.
func (e *quickstartEnv) releaseOrigin(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	const version = "v0.0.0-quickstart.1"
	release := filepath.Join(root, version)
	if err := os.MkdirAll(release, 0o755); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("sema-app-%s-%s-%s", version, runtime.GOOS, runtime.GOARCH)
	build := exec.Command("go", "build", "-ldflags", "-X main.cliVersion="+version, "-o", filepath.Join(release, name), ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build sema-app: %v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(release, name))
	if err != nil {
		t.Fatal(err)
	}
	sums := fmt.Sprintf("%x  %s\n", sha256.Sum256(data), name)
	installer, err := os.ReadFile("../../tools/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string][]byte{
		filepath.Join(release, "SHA256SUMS"): []byte(sums), filepath.Join(root, "latest"): []byte(version + "\n"),
		filepath.Join(root, "install"): installer,
	} {
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	origin := httptest.NewServer(http.FileServer(http.Dir(root)))
	t.Cleanup(origin.Close)
	return origin.URL
}

// startStandInWorker serves the deployed app's slot with a WebSocket echo, and stops it when the
// app's delete begins, as a real worker does.
func (e *quickstartEnv) startStandInWorker(t *testing.T, app string) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte("ok"))
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			kind, data, err := c.Read(r.Context())
			if err != nil || c.Write(r.Context(), kind, data) != nil {
				return
			}
		}
	}))
	t.Cleanup(upstream.Close)
	host, portText, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	ctx, cancel := context.WithCancel(context.Background())
	workerConn, err := pgx.ConnectConfig(ctx, e.conn.Config())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
		_ = workerConn.Close(context.Background())
	})
	go func() {
		defer close(done)
		dir := appdir.LocalRolloutDirectory{Store: e.store, App: app}
		var member appdir.Member
		var replica string
		for ctx.Err() == nil {
			time.Sleep(200 * time.Millisecond)
			// A worker renews its lease; a lapsed one could no longer confirm its stop.
			if replica != "" {
				_ = e.store.Renew(ctx, member)
			}
			var deployed, deleting bool
			_ = workerConn.QueryRow(ctx, "SELECT count(*)>0, bool_or(delete_requested_at IS NOT NULL) FROM "+e.schema+".app_org_revision_state WHERE app=$1", app).Scan(&deployed, &deleting)
			switch {
			case deployed && replica == "" && !deleting:
				m, err := e.store.Join(ctx, appdir.KindAgent, "quickstart-worker", upstream.URL, time.Minute)
				if err != nil {
					continue
				}
				_, claimed, ok, err := dir.ClaimSlot(ctx, m, appdir.SlotClaim{ReplicaID: "quickstart-replica", Host: host, Port: port})
				if err != nil || !ok {
					continue
				}
				if dir.Transition(ctx, m, claimed.ID, appdir.StateStarting, appdir.StateReady) == nil {
					member, replica = m, claimed.ID
				}
			case deleting && replica != "":
				if dir.BeginRetirement(ctx, member, replica) == nil && dir.ConfirmStopped(ctx, member, []string{replica}) == nil {
					replica = ""
				}
			}
		}
	}()
}

func (e *quickstartEnv) devRun(t *testing.T, cwd, home, command string) {
	t.Helper()
	e.devLog = &bytes.Buffer{}
	e.devCmd = exec.Command("/bin/sh", "-c", "exec "+command)
	e.devCmd.Dir = cwd
	e.devCmd.Env = e.processEnv(home)
	e.devCmd.Stdout, e.devCmd.Stderr = e.devLog, e.devLog
	if err := e.devCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.stopDevRun(t) })
	deadline := time.Now().Add(5 * time.Minute)
	for !strings.Contains(e.devLog.String(), "gateway ready") {
		if time.Now().After(deadline) || e.devCmd.ProcessState != nil {
			t.Fatalf("sema-app run never became ready:\n%s", e.devLog.String())
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (e *quickstartEnv) devRunning() bool { return e.devCmd != nil && e.devCmd.ProcessState == nil }

func (e *quickstartEnv) stopDevRun(t *testing.T) {
	if e.devCmd == nil || e.devCmd.Process == nil || e.devCmd.ProcessState != nil {
		return
	}
	_ = e.devCmd.Process.Signal(syscall.SIGINT)
	done := make(chan error, 1)
	go func() { done <- e.devCmd.Wait() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = e.devCmd.Process.Kill()
		<-done
		t.Errorf("sema-app run did not stop on Ctrl-C:\n%s", e.devLog.String())
	}
}

// followBriefly runs a following command for a few seconds; it must still be running (no
// error exit) when stopped.
func (e *quickstartEnv) followBriefly(t *testing.T, cwd, home, command string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "exec "+command)
	cmd.Dir, cmd.Env = cwd, e.processEnv(home)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		t.Fatalf("%s exited early: %v\n%s", command, err, out.String())
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Signal(syscall.SIGINT)
		<-done
	}
}

func (e *quickstartEnv) sessionKey(t *testing.T, app string) string {
	t.Helper()
	key, err := e.store.IssueOrgAppSessionKey(t.Context(), e.owner, e.org, app, "quickstart-backend", 600)
	if err != nil {
		t.Fatal(err)
	}
	return key.Token
}

func (e *quickstartEnv) assertRetired(t *testing.T, app string) {
	t.Helper()
	status, err := e.store.OrgAppDeletionStatus(t.Context(), e.owner, e.org, app)
	if err != nil || status.Phase != "deleted" {
		t.Fatalf("after the quickstart: %+v %v", status, err)
	}
	var open int
	if err := e.conn.QueryRow(t.Context(), "SELECT count(*) FROM "+e.schema+".app_sessions WHERE app=$1 AND state<>'ended'", app).Scan(&open); err != nil || open != 0 {
		t.Fatalf("%d sessions still open (%v)", open, err)
	}
}
