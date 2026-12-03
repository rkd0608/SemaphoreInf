package buildsource

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyRetainedRefusesExtraIgnoredInputs(t *testing.T) {
	project := t.TempDir()
	writeProject(t, project, "Dockerfile", "FROM scratch")
	writeProject(t, project, ".dockerignore", "ignored")
	snapshot, err := Capture(t.Context(), project, "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	var archive bytes.Buffer
	hash, err := snapshot.WriteArchive(t.Context(), &archive)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := Extract(t.Context(), t.TempDir(), snapshot.Manifest(), &archive, hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyRetained(t.Context(), directory, snapshot.Manifest()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ignored", ".env"} {
		writeProject(t, directory, name, "unexpected execution input")
		if err := VerifyRetained(t.Context(), directory, snapshot.Manifest()); err == nil {
			t.Fatal("ignored extra file was accepted", name)
		}
		if err := os.Remove(filepath.Join(directory, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeProject(t, directory, "Dockerfile", "changed content")
	if err := VerifyRetained(t.Context(), directory, snapshot.Manifest()); err == nil {
		t.Fatal("changed retained source was accepted")
	}
}
