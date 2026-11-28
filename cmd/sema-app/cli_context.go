package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appauth"
)

// cliAPIURL is the hosted origin baked in by tools/build_cli_release.py --api-url, so a released
// CLI can run `sema-app auth login` with no flags. SEMA_API_URL and the remembered context win.
var cliAPIURL = ""

// projectSpecFile is the app spec that doubles as the project file, like reactor.yaml: commands
// run inside a project directory take the app's spec and name from it.
const projectSpecFile = "app.json"

// cliContext is what the CLI remembers between commands for one profile. It holds no secret:
// the session token stays in the OS credential store.
type cliContext struct {
	Origin string `json:"origin"`
	Org    string `json:"org,omitempty"`
}

type cliContextStore struct{ dir string }

// defaultCLIContextStore uses SEMA_CONFIG_DIR, else the user config directory.
func defaultCLIContextStore() (cliContextStore, error) {
	if dir := os.Getenv("SEMA_CONFIG_DIR"); dir != "" {
		return cliContextStore{dir: dir}, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return cliContextStore{}, fmt.Errorf("find the user config directory: %w", err)
	}
	return cliContextStore{dir: filepath.Join(base, "sema-app")}, nil
}

func (s cliContextStore) path(profile string) string {
	if profile == "" {
		return filepath.Join(s.dir, "context.json")
	}
	return filepath.Join(s.dir, "context-"+profile+".json")
}

func (s cliContextStore) load(profile string) (cliContext, error) {
	raw, err := os.ReadFile(s.path(profile))
	if errors.Is(err, os.ErrNotExist) {
		return cliContext{}, nil
	}
	if err != nil {
		return cliContext{}, fmt.Errorf("read %s: %w", s.path(profile), err)
	}
	var saved cliContext
	if err := json.Unmarshal(raw, &saved); err != nil {
		return cliContext{}, fmt.Errorf("%s is not valid; delete it and run sema-app auth login: %w", s.path(profile), err)
	}
	return saved, nil
}

func (s cliContextStore) save(profile string, saved cliContext) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", s.dir, err)
	}
	raw, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return err
	}
	staged, err := os.CreateTemp(s.dir, ".context-*")
	if err != nil {
		return fmt.Errorf("save the CLI context: %w", err)
	}
	defer func() { _ = os.Remove(staged.Name()) }()
	_, err = staged.Write(append(raw, '\n'))
	if closeErr := staged.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(staged.Name(), 0o600)
	}
	if err == nil {
		err = os.Rename(staged.Name(), s.path(profile))
	}
	if err != nil {
		return fmt.Errorf("save the CLI context: %w", err)
	}
	return nil
}

// currentCLIContext reads the active profile's context; a read failure is reported once and
// treated as no context, so a damaged file never blocks a command that names its flags.
func currentCLIContext() cliContext {
	store, err := defaultCLIContextStore()
	if err != nil {
		return cliContext{}
	}
	saved, err := store.load(cliProfile())
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "warning:", err)
		return cliContext{}
	}
	return saved
}

// resolveAPIBase: SEMA_API_URL, then the remembered origin, then the build's default.
func resolveAPIBase(env string, saved cliContext, baked string) string {
	for _, candidate := range []string{env, saved.Origin, baked} {
		if value := strings.TrimRight(strings.TrimSpace(candidate), "/"); value != "" {
			return value
		}
	}
	return ""
}

// apiBase is resolveAPIBase for the running process.
func apiBase() string {
	return resolveAPIBase(os.Getenv("SEMA_API_URL"), currentCLIContext(), cliAPIURL)
}

// defaultOrg: --org, then SEMA_ORG, then the organization remembered for this exact origin.
func defaultOrg(flagOrg, env, base string, saved cliContext) string {
	switch {
	case flagOrg != "":
		return flagOrg
	case env != "":
		return env
	case saved.Org != "" && saved.Origin == base:
		return saved.Org
	}
	return ""
}

// orgFor is defaultOrg for the running process.
func orgFor(flagOrg, base string) string {
	return defaultOrg(flagOrg, os.Getenv("SEMA_ORG"), base, currentCLIContext())
}

type projectSpec struct {
	path string
	name string
}

// projectApp reads dir/app.json when present. A file without a name is an error, because
// silently ignoring it would send a command to the wrong app.
func projectApp(dir string) (projectSpec, bool, error) {
	path := filepath.Join(dir, projectSpecFile)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return projectSpec{}, false, nil
	}
	if err != nil {
		return projectSpec{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	var parsed struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Name == "" {
		return projectSpec{}, false, fmt.Errorf("%s must be an app spec with a name", path)
	}
	return projectSpec{path: path, name: parsed.Name}, true, nil
}

// workingProject is projectApp for the current directory.
func workingProject() (projectSpec, bool, error) {
	dir, err := os.Getwd()
	if err != nil {
		return projectSpec{}, false, err
	}
	return projectApp(dir)
}

// applyAppDefaults fills --spec for deploy and --name for single-app commands from the project.
// list and usage keep their organization-wide meaning when --name is absent.
func applyAppDefaults(verb string, spec, name *string, project projectSpec, found bool) {
	if !found {
		return
	}
	switch verb {
	case "deploy":
		if *spec == "" {
			*spec = project.path
		}
	case "list", "usage":
	default:
		if *name == "" {
			*name = project.name
		}
	}
}

// chooseLoginOrg picks the organization to remember after sign-in: the requested one, else the
// only active one, else the previous choice if it is still active. Otherwise it explains how to
// choose or create one and remembers none.
func chooseLoginOrg(ctx context.Context, client *http.Client, origin, token, requested, previous string, out io.Writer) (string, error) {
	data, err := requestCLIAPI(ctx, client, http.MethodGet, origin+"/v1/orgs", token, nil, "", true)
	if err != nil {
		return "", fmt.Errorf("list your organizations: %w", err)
	}
	var reply struct {
		Data []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return "", errors.New("the API returned an invalid organization list")
	}
	type org struct{ id, name string }
	var active []org
	for _, o := range reply.Data {
		if o.State == "active" {
			active = append(active, org{o.ID, o.Name})
		}
	}
	use := func(o org) (string, error) {
		_, err := fmt.Fprintf(out, "Using organization %s (%s)\n", o.name, o.id)
		return o.id, err
	}
	for _, want := range []string{requested, previous} {
		if want == "" {
			continue
		}
		for _, o := range active {
			if o.id == want {
				return use(o)
			}
		}
		if want == requested {
			return "", fmt.Errorf("you are not an active member of organization %s", requested)
		}
	}
	switch len(active) {
	case 0:
		_, err = fmt.Fprintln(out, "You have no organization yet. Create one with: sema-app org create --name NAME")
		return "", err
	case 1:
		return use(active[0])
	}
	_, _ = fmt.Fprintln(out, "You belong to several organizations:")
	for _, o := range active {
		_, _ = fmt.Fprintf(out, "  %s  %s\n", o.id, o.name)
	}
	_, err = fmt.Fprintln(out, "Choose one with: sema-app org use ORG_ID")
	return "", err
}

// rememberLogin records the origin and organization after a successful sign-in.
func rememberLogin(ctx context.Context, client *http.Client, origin, requested string, out io.Writer) error {
	store, err := defaultCLIContextStore()
	if err != nil {
		return err
	}
	previous, err := store.load(cliProfile())
	if err != nil {
		previous = cliContext{}
	}
	token, err := osCLICredentials{}.load(ctx, origin)
	if err != nil {
		return err
	}
	prior := ""
	if previous.Origin == origin {
		prior = previous.Org
	}
	org, err := chooseLoginOrg(ctx, client, origin, token, requested, prior, out)
	if err != nil {
		return err
	}
	return store.save(cliProfile(), cliContext{Origin: origin, Org: org})
}

// useOrg is `sema-app org use ORG_ID`: it checks membership, then remembers the choice.
func useOrg(ctx context.Context, origin, org string, out io.Writer) error {
	if !appauth.HTTPSOrigin(origin) {
		return usageError("org use needs a hosted HTTPS origin; run sema-app auth login first")
	}
	store, err := defaultCLIContextStore()
	if err != nil {
		return err
	}
	token, err := osCLICredentials{}.load(ctx, origin)
	if err != nil {
		return err
	}
	client := hostedHTTPClient()
	defer client.CloseIdleConnections()
	chosen, err := chooseLoginOrg(ctx, client, origin, token, org, "", out)
	if err != nil {
		return err
	}
	return store.save(cliProfile(), cliContext{Origin: origin, Org: chosen})
}

// forgetLoginOrg drops the remembered organization after sign-out and keeps the origin, so
// the next `sema-app auth login` needs no flags.
func forgetLoginOrg(origin string) error {
	store, err := defaultCLIContextStore()
	if err != nil {
		return err
	}
	saved, err := store.load(cliProfile())
	if err != nil || saved.Origin != origin || saved.Org == "" {
		return nil
	}
	return store.save(cliProfile(), cliContext{Origin: origin})
}
