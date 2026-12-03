package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/buildworker"
)

func runBuildWorker(args []string) error {
	flags := flag.NewFlagSet("build-worker", flag.ContinueOnError)
	source := flags.String("source", "", "absolute path to the verified source tree")
	manifest := flags.String("manifest", "", "source manifest JSON file")
	sha := flags.String("source-sha256", "", "expected canonical source manifest digest")
	client := flags.String("buildctl", "", "absolute path to the pinned BuildKit client")
	clientSHA := flags.String("buildctl-sha256", "", "expected BuildKit client digest")
	socket := flags.String("socket", "", "absolute path to the local attempt's BuildKit socket")
	transfer := flags.Bool("transfer-stdin", false, "read attempt transfer grants from standard input")
	scratch := flags.String("scratch", "", "existing absolute private scratch directory for transfer mode")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("build-worker requires named options")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	request := buildworker.Request{Buildctl: *client, BuildctlSHA256: *clientSHA, Socket: *socket}
	if *transfer {
		if *source != "" || *manifest != "" || *sha != "" || *scratch == "" {
			return errors.New("transfer mode requires private scratch and obtains its source through the attempt grant")
		}
		grant, err := buildworker.DecodeTransfer(os.Stdin)
		if err != nil {
			return err
		}
		receipt, err := buildworker.BuildAndUpload(ctx, grant, request, *scratch, os.Stderr)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(receipt)
	}
	if *manifest == "" || *scratch != "" {
		return errors.New("build-worker requires a source manifest and named options")
	}
	input, err := os.Open(*manifest)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	const maxManifest = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(input, maxManifest+1))
	if err != nil {
		return err
	}
	var sourceManifest buildsource.Manifest
	if len(raw) > maxManifest || json.Unmarshal(raw, &sourceManifest) != nil {
		return errors.New("invalid build-worker source manifest")
	}
	request.SourceDir, request.SourceSHA256, request.Source = *source, *sha, sourceManifest
	return buildworker.Build(ctx, request, os.Stdout, os.Stderr)
}
