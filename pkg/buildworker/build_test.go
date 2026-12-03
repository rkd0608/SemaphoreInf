package buildworker

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/buildsource"
)

func TestBuildChecksSourceAndClientBeforeRunning(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "sbk-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	socket := filepath.Join(root, "buildkit.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(source, "Dockerfile")
	if err := os.WriteFile(file, []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := buildsource.Capture(t.Context(), source, "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	manifest := snapshot.Manifest()
	digest, err := manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SEMA_TEST_GUEST_PRIVATE_INPUT", "fixture-value")
	client := filepath.Join(root, "buildctl")
	instructions := []byte(`#!/bin/sh
set -eu
test -z "${SEMA_TEST_GUEST_PRIVATE_INPUT:-}"
test -d "$DOCKER_CONFIG"
test ! -e "$DOCKER_CONFIG/config.json"
printf '%s\n' "$@" >&2
printf '\033[0m' >&2
printf 'archive'
`)
	if err := os.WriteFile(client, instructions, 0o700); err != nil {
		t.Fatal(err)
	}
	request := Request{SourceDir: source, SourceSHA256: digest, Source: manifest,
		Buildctl: client, BuildctlSHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(instructions)), Socket: socket}
	var output, log bytes.Buffer
	wrongPin := request
	wrongPin.BuildctlSHA256 = digest
	if err := Build(t.Context(), wrongPin, &output, &log); err == nil || output.Len() != 0 || log.Len() != 0 {
		t.Fatal("a different client reached execution", err)
	}
	if err := Build(t.Context(), request, &output, &log); err != nil {
		t.Fatal(err)
	}
	if output.String() != "archive" || bytes.Contains(log.Bytes(), []byte{0x1b}) {
		t.Fatal("output and log channels were not kept separate", output.String(), log.String())
	}
	for _, argument := range []string{
		"unix://" + socket, "dockerfile.v0", "context=" + source,
		"filename=Dockerfile", "platform=linux/amd64", "--no-cache", "type=oci,tar=true,oci-mediatypes=true",
	} {
		if !strings.Contains(log.String(), argument+"\n") {
			t.Fatalf("missing pinned BuildKit option %q", argument)
		}
	}
	if err := os.WriteFile(file, []byte("FROM scratch\nCOPY . /\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := Build(t.Context(), request, &output, &log); err == nil || output.Len() != 0 {
		t.Fatal("changed retained source reached the build", err)
	}
}

func TestBuildRefusesAlternateFrontendFormats(t *testing.T) {
	root := t.TempDir()
	filename := "Dockerfile"
	for _, body := range []string{
		"\xef\xbb\xbf#!fixture\r\n# SyNtAx = example.invalid/dockerfile\r\nFROM scratch",
		"// syntax=example.invalid/dockerfile\nFROM scratch",
		`{ "syntax": "example.invalid/dockerfile" }`,
	} {
		if err := os.WriteFile(filepath.Join(root, filename), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkFrontend(root, filename); err == nil {
			t.Fatal("customer-selected frontend passed", body)
		}
	}
	if err := os.WriteFile(filepath.Join(root, filename), []byte("# escape=\\\nFROM scratch\n# syntax=only a comment\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkFrontend(root, filename); err != nil {
		t.Fatal(err)
	}
}

func TestBuildOutputAndLogsRespectBounds(t *testing.T) {
	var output bytes.Buffer
	export := &exportWriter{writer: &output, remaining: 3}
	if _, err := export.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := export.Write([]byte("d")); err == nil || output.String() != "abc" {
		t.Fatal("oversized export passed", err)
	}
	output.Reset()
	log := &buildLog{writer: &output, remaining: 3}
	for _, chunk := range []string{"\x1babc", "discard"} {
		if n, err := log.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatal("log writer did not drain the input", err)
		}
	}
	if output.String() != "?ab"+logTruncated {
		t.Fatal("incorrect log truncation", output.String())
	}
}
