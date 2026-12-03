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
)

func runImageSnapshot(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app image snapshot", flag.ContinueOnError)
	jsonOutputFlag(flags)
	directory := flags.String("context", ".", "local project directory")
	dockerfile := flags.String("file", "Dockerfile", "Dockerfile relative to the project")
	archivePath := flags.String("archive", "", "write captured source to this new tar file")
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usageError("image snapshot accepts options only")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	snapshot, err := buildsource.Capture(ctx, *directory, *dockerfile)
	if err != nil {
		return err
	}
	defer func() { _ = snapshot.Close() }()
	manifest := snapshot.Manifest()
	sourceDigest, err := manifest.Digest()
	if err != nil {
		return err
	}
	archiveDigest := ""
	if *archivePath != "" {
		file, err := os.OpenFile(*archivePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		archiveDigest, err = snapshot.WriteArchive(ctx, file)
		err = errors.Join(err, file.Close())
		if err != nil {
			_ = os.Remove(*archivePath)
			return err
		}
	}
	var total int64
	for _, file := range manifest.Files {
		total += file.Size
	}
	return json.NewEncoder(out).Encode(struct {
		Manifest      buildsource.Manifest `json:"manifest"`
		SourceSHA256  string               `json:"source_sha256"`
		ArchiveSHA256 string               `json:"archive_sha256,omitempty"`
		Bytes         int64                `json:"bytes"`
	}{manifest, sourceDigest, archiveDigest, total})
}
