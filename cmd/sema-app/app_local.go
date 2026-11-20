package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	appstarter "github.com/semaphoreinf/platform/apps"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func runAppInit(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app init", flag.ContinueOnError)
	template := flags.String("template", "websocket", "starter template (websocket)")
	dir := flags.String("dir", "", "new project directory (defaults to NAME)")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: sema-app init [options] NAME")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("init requires one app name")
	}
	if *template != "websocket" {
		return errors.New("the available starter template is websocket")
	}
	name := flags.Arg(0)
	if *dir == "" {
		*dir = name
	}
	files, err := appstarter.WebSocket(name)
	if err != nil {
		return err
	}
	if err := writeStarter(*dir, files); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Created %s. See README.md in that directory.\n", *dir)
	return err
}

func writeStarter(dir string, files []appstarter.File) (result error) {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return fmt.Errorf("create project directory: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.Join(err, os.Remove(dir))
	}
	var created []string
	defer func() {
		if result == nil {
			_ = root.Close()
			return
		}
		for _, name := range created {
			result = errors.Join(result, root.Remove(name))
		}
		result = errors.Join(result, root.Close(), os.Remove(dir))
	}()
	for _, entry := range files {
		mode := os.FileMode(0o644)
		if entry.Executable {
			mode = 0o755
		}
		file, err := root.OpenFile(entry.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		created = append(created, entry.Name)
		_, err = file.Write(entry.Data)
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
	}
	return nil
}

func runLocalApp(args []string) error {
	flags := flag.NewFlagSet("sema-app app run", flag.ContinueOnError)
	path := flags.String("spec", "app.json", "app spec file")
	proofPath := flags.String("image-proof", "", "registry document proof for an exact Linux amd64 image")
	artifactRoot := flags.String("artifact-root", "", "private local store containing the prepared artifact bundle")
	org := flags.String("org", "", "organization that owns the prepared artifact bundle")
	listen := flags.String("listen", "127.0.0.1:8080", "loopback WebSocket gateway address")
	control := flags.String("control", "127.0.0.1:8097", "loopback management address")
	hostPort := flags.Int("host-port", 0, "first loopback port published by Docker (defaults to the spec port)")
	usage := flags.String("usage-log", "sema-usage.jsonl", "local session-minutes journal")
	gpus := flags.String("gpus", "", "operator-allocated GPU IDs, comma separated")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("app run accepts options only")
	}
	spec, err := appspec.Load(*path)
	if err != nil {
		return err
	}
	if spec.Protocol != "websocket" {
		return errors.New("app run currently supports the local WebSocket gateway")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts := agent.AppReplicaOptions{Labels: map[string]string{"semaphore.local-app": spec.Name}}
	if *proofPath != "" {
		raw, err := readImageProof(*proofPath)
		if err != nil {
			return err
		}
		var proof appspec.ImageProof
		if err := json.Unmarshal(raw, &proof); err != nil {
			return fmt.Errorf("decode image proof: %w", err)
		}
		resolved, err := proof.Resolve(spec.Image)
		if err != nil {
			return err
		}
		opts.ResolvedImage = &resolved
	}
	if spec.Artifacts != nil {
		if *artifactRoot == "" || *org == "" || opts.ResolvedImage == nil || spec.GPU.Count != 0 {
			return errors.New("local artifact-backed apps require a CPU spec, --artifact-root, --org, and --image-proof")
		}
		opts.ArtifactStore, err = appartifact.OpenLocal(*artifactRoot)
		if err != nil {
			return err
		}
		opts.Organization = *org
		if _, err := opts.ArtifactStore.Verify(ctx, opts.Organization, spec); err != nil {
			return fmt.Errorf("verify prepared artifact bundle: %w", err)
		}
	} else if *artifactRoot != "" || *org != "" {
		return errors.New("--artifact-root and --org require an artifact manifest")
	}
	if *hostPort == 0 {
		*hostPort = spec.Port
	}
	var ids []string
	if *gpus != "" {
		ids = strings.Split(*gpus, ",")
	}
	factory, err := replicaFactory(spec, *hostPort, ids, opts)
	if err != nil {
		return err
	}
	return serveGateway(ctx, nil, spec, *control, *listen, "local", os.Getenv("SEMA_APP_CONTROL_TOKEN"),
		os.Getenv("SEMA_APP_SESSION_TOKEN"), *usage, gatewayPoolOptions{Factory: factory, IdleTimeout: time.Minute})
}
