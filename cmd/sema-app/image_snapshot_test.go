package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/semaphoreinf/platform/pkg/buildsource"
)

func TestImageSnapshotPreviewMatchesArchive(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".env"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	var preview, archived bytes.Buffer
	if err := runImage("snapshot", []string{"--context", project}, &preview); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "source.tar")
	if err := runImage("snapshot", []string{"--context", project, "--archive", dest}, &archived); err != nil {
		t.Fatal(err)
	}
	var a, b struct {
		Manifest buildsource.Manifest `json:"manifest"`
		Source   string               `json:"source_sha256"`
		Archive  string               `json:"archive_sha256"`
	}
	if err := json.Unmarshal(preview.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(archived.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if a.Source == "" || a.Source != b.Source || b.Archive == "" || len(b.Manifest.Files) != 1 {
		t.Fatal("preview and archive identities disagree or private file included")
	}
	file, err := os.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := buildsource.Extract(t.Context(), t.TempDir(), b.Manifest, file, b.Archive); err != nil {
		t.Fatal(err)
	}
	if err := runImageSnapshot([]string{"--context", project, "--archive", dest}, &bytes.Buffer{}); err == nil {
		t.Fatal("snapshot overwrote an existing archive")
	}
	// Exercise the real command dispatcher and its action allowlist.
	if err := run([]string{"image", "snapshot", "--context", project}); err != nil {
		t.Fatal(err)
	}
}
