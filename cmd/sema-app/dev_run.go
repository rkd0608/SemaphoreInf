package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// devSessionFile holds `sema-app run`'s session token for `app test` and ./client.sh in the
// same project. It is private to the user, local to this machine, and removed on exit.
const devSessionFile = ".sema/dev-session"

// devURLFile holds the session URL `sema-app run` serves on, for `app test` and ./client.sh:
// run moves off 8080 when another program already listens there (Plan 26 J7).
const devURLFile = ".sema/dev-url"

// Default local gateway and management ports. run falls back to free loopback ports.
const (
	devGatewayPort = 8080
	devControlPort = 8097
)

// runDevApp is `sema-app run`: inside a project, build the Dockerfile for this machine's
// platform (when there is one), then serve the app behind the local gateway with fresh
// development tokens, so editing server.py and running again is the whole loop.
func runDevApp(args []string, out io.Writer) error {
	if slices.ContainsFunc(args, helpFlag) {
		return printDevRunHelp(out)
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	project, found, err := projectApp(dir)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("no app.json here. Create a project with sema-app init NAME, or cd into one")
	}
	spec, err := loadProjectSpecForRun(project.path)
	if err != nil {
		return err
	}
	if !localGatewayProtocol(spec.Protocol) {
		return fmt.Errorf("sema-app run serves WebSocket and HTTP-stream apps on this machine; %s uses %s, so try it with sema-app deploy", spec.Name, spec.Protocol)
	}
	runArgs := []string{"--spec", project.path}
	view := newRunView(out, spec.Name)
	if _, err := os.Stat(filepath.Join(dir, "Dockerfile")); err == nil {
		tag := "sema-local/" + spec.Name + ":dev"
		if view == nil {
			say(out, "Building %s from the Dockerfile", tag)
		}
		if err := view.build(tag, func(log io.Writer) error { return buildDevImage(dir, tag, log) }); err != nil {
			return err
		}
		runArgs = append(runArgs, "--local-image", tag)
	}
	listen, moved, err := devListenAddresses(args)
	if err != nil {
		return err
	}
	runArgs = append(runArgs, listen...)
	sessionURL := localSessionURL(appspec.Spec{Name: spec.Name, Protocol: spec.Protocol, Path: spec.Path}, devGatewayAddress(args, listen))
	cleanup, err := ensureDevTokens(dir, sessionURL)
	if err != nil {
		return err
	}
	defer cleanup()
	for _, note := range moved {
		say(out, "%s", note)
	}
	if view != nil {
		stopWatch := view.watchReady(devControlAddress(args, listen), os.Getenv("SEMA_APP_CONTROL_TOKEN"), sessionURL, readyHint(spec.Protocol, dir, sessionURL))
		defer stopWatch()
		return runLocalApp(append(runArgs, args...))
	}
	say(out, "Running %s at %s", spec.Name, sessionURL)
	if spec.Protocol == "http_stream" {
		say(out, "When it says ready, stream from another terminal: cd %s && curl -N -H \"Authorization: Bearer $(cat %s)\" %s",
			shellQuote(dir), devSessionFile, sessionURL)
	} else {
		say(out, "When it says ready, test it from another terminal: cd %s && ./client.sh", shellQuote(dir))
	}
	say(out, "Press Ctrl-C to stop.")
	return runLocalApp(append(runArgs, args...))
}

// printDevRunHelp answers `sema-app run --help` without needing a project: run forwards
// its options to `sema-app app run`, so it points there for the full list.
func printDevRunHelp(out io.Writer) error {
	_, err := fmt.Fprintf(out, `Usage: sema-app run [options]

Run inside a project folder (one with app.json). Builds the Dockerfile for linux/amd64,
then serves the app behind a local gateway with development tokens. Ctrl-C stops it.

Options:
  -listen string
    	local gateway address (default 127.0.0.1:%d, or a free port when that is taken)
  -control string
    	local management address (default 127.0.0.1:%d, or a free port when that is taken)

Other options are passed to sema-app app run; see sema-app app run --help.
`, devGatewayPort, devControlPort)
	return err
}

func loadProjectSpecForRun(path string) (projectSpecFields, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return projectSpecFields{}, err
	}
	return parseProjectSpecFields(raw)
}

// buildDevImage builds linux/amd64, the platform deploy builds and workers run, so a local run
// exercises the same image as production (Docker Desktop emulates it on Apple silicon).
func buildDevImage(dir, tag string, log io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "buildx", "build", "--load", "--platform", appspec.ExactImagePlatform,
		"--progress=plain", "--tag", tag, "--", dir)
	if log == nil {
		log = os.Stderr
	}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return imageCommandError(ctx, err, "the Dockerfile did not build")
	}
	return nil
}

// devListenAddresses returns --listen and --control arguments for run: the default ports when
// they are free, otherwise free loopback ports, with a note for each port it moved. Ports the
// developer passed explicitly are left to them.
func devListenAddresses(args []string) ([]string, []string, error) {
	var extra, notes []string
	for _, port := range []struct {
		flag    string
		port    int
		purpose string
	}{{"listen", devGatewayPort, "gateway"}, {"control", devControlPort, "management"}} {
		if hasFlag(args, port.flag) {
			continue
		}
		addr, err := freeLoopbackAddress(port.port)
		if err != nil {
			return nil, nil, err
		}
		if addr != net.JoinHostPort("127.0.0.1", strconv.Itoa(port.port)) {
			notes = append(notes, fmt.Sprintf("Port %d is in use, so the local %s uses %s", port.port, port.purpose, addr))
		}
		extra = append(extra, "--"+port.flag, addr)
	}
	return extra, notes, nil
}

// devGatewayAddress is the gateway address run will serve on: the developer's --listen, or the
// one devListenAddresses chose.
func devGatewayAddress(args, chosen []string) string {
	for _, list := range [][]string{args, chosen} {
		if value, ok := flagValue(list, "listen"); ok {
			return value
		}
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(devGatewayPort))
}

// freeLoopbackAddress returns 127.0.0.1:preferred when it can be bound, else a free port.
func freeLoopbackAddress(preferred int) (string, error) {
	for _, addr := range []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(preferred)), "127.0.0.1:0"} {
		listener, err := net.Listen("tcp4", addr)
		if err != nil {
			continue
		}
		chosen := listener.Addr().String()
		if err := listener.Close(); err != nil {
			return "", err
		}
		return chosen, nil
	}
	return "", errors.New("no free loopback port for the local gateway")
}

func hasFlag(args []string, name string) bool {
	_, ok := flagValue(args, name)
	return ok
}

// flagValue finds -name/--name VALUE or -name=/--name=VALUE in args.
func flagValue(args []string, name string) (string, bool) {
	for i, arg := range args {
		trimmed := strings.TrimLeft(arg, "-")
		if trimmed == arg || len(arg)-len(trimmed) > 2 {
			continue
		}
		if value, ok := strings.CutPrefix(trimmed, name+"="); ok {
			return value, true
		}
		if trimmed == name && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// ensureDevTokens creates the local gateway's control and session tokens when the developer
// has not set them, and shares the session token and URL with ./client.sh through
// devSessionFile and devURLFile.
func ensureDevTokens(dir, sessionURL string) (func(), error) {
	for _, name := range []string{"SEMA_APP_CONTROL_TOKEN", "SEMA_APP_SESSION_TOKEN"} {
		if os.Getenv(name) != "" {
			continue
		}
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, err
		}
		if err := os.Setenv(name, hex.EncodeToString(raw[:])); err != nil {
			return nil, err
		}
	}
	path := filepath.Join(dir, devSessionFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(path, []byte(os.Getenv("SEMA_APP_SESSION_TOKEN")+"\n"), 0o600); err != nil {
		return nil, err
	}
	urlPath := filepath.Join(dir, devURLFile)
	if err := writeFileAtomic(urlPath, []byte(sessionURL+"\n"), 0o600); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return func() {
		_ = os.Remove(path)
		_ = os.Remove(urlPath)
	}, nil
}

// projectSpecFields is the part of app.json that run checks before the full validation that
// app run performs.
type projectSpecFields struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Path     string `json:"path"`
}

func parseProjectSpecFields(raw []byte) (projectSpecFields, error) {
	var fields projectSpecFields
	if err := json.Unmarshal(raw, &fields); err != nil || fields.Name == "" {
		return projectSpecFields{}, errors.New("app.json must be an app spec with a name")
	}
	return fields, nil
}

// shellQuote quotes a path for a POSIX shell when it holds anything beyond plain path characters.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+@:", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
