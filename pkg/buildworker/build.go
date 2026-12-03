// Package buildworker runs the fixed BuildKit invocation inside one provisioned
// build attempt. Machine creation, network policy and registry publication live
// in the trusted supervisor outside the worker.
package buildworker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/buildexport"
	"github.com/semaphoreinf/platform/pkg/buildsource"
)

const (
	buildDeadline = 20 * time.Minute
	maxLogBytes   = 10 << 20
	logTruncated  = "\n[BuildKit log limit reached]\n"
)

type Request struct {
	SourceDir      string
	SourceSHA256   string
	Source         buildsource.Manifest
	Buildctl       string
	BuildctlSHA256 string
	Socket         string
}

// Build streams an OCI tar and bounded logs on independent writers. The caller
// must keep the output private until Build succeeds and independently verify it
// before publication. The provisioner owns the daemon pin and VM resource bounds.
func Build(ctx context.Context, request Request, output, logs io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, buildDeadline)
	defer cancel()
	source, err := request.Source.Digest()
	if err != nil || source != request.SourceSHA256 || !filepath.IsAbs(request.SourceDir) {
		return errors.New("invalid build source identity")
	}
	if err := buildsource.VerifyRetained(ctx, request.SourceDir, request.Source); err != nil {
		return fmt.Errorf("verify build source: %w", err)
	}
	if err := checkFrontend(request.SourceDir, request.Source.Dockerfile); err != nil {
		return err
	}
	if !filepath.IsAbs(request.Buildctl) || !filepath.IsAbs(request.Socket) {
		return errors.New("absolute BuildKit client and socket paths required")
	}
	socket, err := os.Lstat(request.Socket)
	if err != nil || socket.Mode()&os.ModeSocket == 0 {
		return errors.New("build requires the attempt's local Unix socket")
	}
	if err := checkBuildctl(request.Buildctl, request.BuildctlSHA256); err != nil {
		return err
	}
	authRoot, err := os.MkdirTemp("", "sema-build-auth-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(authRoot) }()
	cmd := exec.CommandContext(ctx, request.Buildctl, "--addr", "unix://"+request.Socket, "build",
		"--frontend", "dockerfile.v0", "--local", "context="+request.SourceDir,
		"--local", "dockerfile="+request.SourceDir, "--opt", "filename="+request.Source.Dockerfile,
		"--opt", "platform="+appspec.ExactImagePlatform, "--no-cache", "--progress", "plain",
		"--output", "type=oci,tar=true,oci-mediatypes=true")
	cmd.Env = []string{"DOCKER_CONFIG=" + authRoot, "PATH=/usr/bin:/bin"}
	export := &exportWriter{writer: output, remaining: buildexport.MaxArchiveBytes}
	cmd.Stdout = export
	cmd.Stderr = &buildLog{writer: logs, remaining: maxLogBytes - len(logTruncated)}
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("BuildKit build: %w", err)
	}
	if export.remaining == buildexport.MaxArchiveBytes {
		return errors.New("BuildKit returned an empty export")
	}
	return nil
}

func checkBuildctl(path, digest string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return errors.New("build requires a regular pinned BuildKit client")
	}
	input, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, input); err != nil {
		return err
	}
	if digest != fmt.Sprintf("sha256:%x", hash.Sum(nil)) {
		return errors.New("BuildKit client differs from its configured digest")
	}
	return nil
}

// The pinned builtin frontend is the only initial frontend. BuildKit's
// detector accepts comment, slash-comment and JSON forms, after BOM/shebang.
func checkFrontend(directory, filename string) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	input, err := root.Open(filename)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	reader := bufio.NewScanner(input)
	for reader.Scan() {
		line := bytes.TrimSpace(bytes.TrimPrefix(reader.Bytes(), []byte{0xef, 0xbb, 0xbf}))
		if len(line) == 0 {
			continue
		}
		if line[0] == '{' {
			return errors.New("custom Dockerfile frontends are disabled")
		}
		var comment []byte
		switch {
		case bytes.HasPrefix(line, []byte("#")):
			comment = line[1:]
		case bytes.HasPrefix(line, []byte("//")):
			comment = line[2:]
		default:
			return nil
		}
		key, _, found := strings.Cut(string(comment), "=")
		if found && strings.EqualFold(strings.TrimSpace(key), "syntax") {
			return errors.New("custom Dockerfile frontends are disabled")
		}
	}
	return reader.Err()
}

type exportWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *exportWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.remaining {
		return 0, errors.New("BuildKit export exceeds its byte limit")
	}
	n, err := w.writer.Write(data)
	w.remaining -= int64(n)
	return n, err
}

type buildLog struct {
	writer    io.Writer
	remaining int
	limited   bool
}

func (w *buildLog) Write(data []byte) (int, error) {
	n := min(w.remaining, len(data))
	if n > 0 {
		chunk := bytes.Clone(data[:n])
		for i, b := range chunk {
			if b < 0x20 && b != '\n' && b != '\t' || b == 0x7f {
				chunk[i] = '?'
			}
		}
		if _, err := w.writer.Write(chunk); err != nil {
			return 0, err
		}
		w.remaining -= n
	}
	if n < len(data) && !w.limited {
		if _, err := io.WriteString(w.writer, logTruncated); err != nil {
			return n, err
		}
		w.limited = true
	}
	return len(data), nil
}
