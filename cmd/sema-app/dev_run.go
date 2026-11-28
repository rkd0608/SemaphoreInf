package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// devSessionFile holds `sema-app run`'s session token for `app test` and ./client.sh in the
// same project. It is private to the user, local to this machine, and removed on exit.
const devSessionFile = ".sema/dev-session"

// runDevApp is `sema-app run`: inside a project, build the Dockerfile for this machine's
// platform (when there is one), then serve the app behind the local gateway with fresh
// development tokens, so editing server.py and running again is the whole loop.
func runDevApp(args []string, out io.Writer) error {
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
	if spec.Protocol != "websocket" {
		return fmt.Errorf("sema-app run serves WebSocket apps on this machine today; %s uses %s, so try it with sema-app deploy", spec.Name, spec.Protocol)
	}
	runArgs := []string{"--spec", project.path}
	if _, err := os.Stat(filepath.Join(dir, "Dockerfile")); err == nil {
		tag := "sema-local/" + spec.Name + ":dev"
		say(out, "Building %s from the Dockerfile", tag)
		if err := buildDevImage(dir, tag); err != nil {
			return err
		}
		runArgs = append(runArgs, "--local-image", tag)
	}
	cleanup, err := ensureDevTokens(dir)
	if err != nil {
		return err
	}
	defer cleanup()
	say(out, "Running %s at ws://127.0.0.1:8080/v1/apps/%s/sessions", spec.Name, spec.Name)
	say(out, "When it says ready, test it from another terminal in this directory: ./client.sh")
	say(out, "Press Ctrl-C to stop.")
	return runLocalApp(append(runArgs, args...))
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
func buildDevImage(dir, tag string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "buildx", "build", "--load", "--platform", appspec.ExactImagePlatform,
		"--progress=plain", "--tag", tag, "--", dir)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return imageCommandError(ctx, err, "the Dockerfile did not build")
	}
	return nil
}

// ensureDevTokens creates the local gateway's control and session tokens when the developer
// has not set them, and shares the session token with ./client.sh through devSessionFile.
func ensureDevTokens(dir string) (func(), error) {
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
	return func() { _ = os.Remove(path) }, nil
}

// projectSpecFields is the part of app.json that run checks before the full validation that
// app run performs.
type projectSpecFields struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
}

func parseProjectSpecFields(raw []byte) (projectSpecFields, error) {
	var fields projectSpecFields
	if err := json.Unmarshal(raw, &fields); err != nil || fields.Name == "" {
		return projectSpecFields{}, errors.New("app.json must be an app spec with a name")
	}
	return fields, nil
}
