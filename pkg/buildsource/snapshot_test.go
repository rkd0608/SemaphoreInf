package buildsource

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func writeProject(t *testing.T, root, name, value string) {
	t.Helper()
	dest := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotIgnoreIdentityAndRoundTrip(t *testing.T) {
	root := t.TempDir()
	for name, value := range map[string]string{
		"Dockerfile":                "FROM scratch\nCOPY . /\n",
		".dockerignore":             "*\n!src/**\n!.env\n!weights/**\n",
		"src/main.txt":              "captured bytes",
		".env":                      "private",
		"weights/model.safetensors": "private",
		".git/config":               "private",
		".sema/remote-deployments/operation.json": "private operation receipt",
		"src/.aws/config":                         "private",
		"src/model.BIN":                           "private",
		"drop.txt":                                "ignored",
	} {
		writeProject(t, root, name, value)
	}
	snapshot, err := Capture(t.Context(), root, "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	manifest := snapshot.Manifest()
	var paths []string
	for _, file := range manifest.Files {
		paths = append(paths, file.Path)
	}
	if !reflect.DeepEqual(paths, []string{".dockerignore", "Dockerfile", "src/main.txt"}) {
		t.Fatal(paths)
	}
	firstDigest, err := manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := Capture(t.Context(), root, "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = repeated.Close() }()
	secondDigest, _ := repeated.Manifest().Digest()
	if firstDigest != secondDigest {
		t.Fatal("identical captured source changed identity")
	}
	writeProject(t, root, "src/main.txt", "changed after capture")
	var archive, again bytes.Buffer
	archiveDigest, err := snapshot.WriteArchive(t.Context(), &archive)
	if err != nil {
		t.Fatal(err)
	}
	repeatArchiveDigest, err := repeated.WriteArchive(t.Context(), &again)
	if err != nil || archiveDigest != repeatArchiveDigest || !bytes.Equal(archive.Bytes(), again.Bytes()) {
		t.Fatal("archive bytes changed across identical snapshots", err)
	}
	parent := t.TempDir()
	extracted, err := Extract(t.Context(), parent, manifest, bytes.NewReader(archive.Bytes()), archiveDigest)
	if err != nil {
		t.Fatal(err)
	}
	value, err := os.ReadFile(filepath.Join(extracted, "src", "main.txt"))
	if err != nil || string(value) != "captured bytes" {
		t.Fatalf("%q %v", value, err)
	}
	corrupt := bytes.Replace(archive.Bytes(), []byte("captured bytes"), []byte("tampered data"), 1)
	if dir, err := Extract(t.Context(), parent, manifest, bytes.NewReader(corrupt), digest(corrupt)); err == nil || dir != "" {
		t.Fatal("corrupt file was accepted")
	}
	children, err := os.ReadDir(parent)
	if err != nil || len(children) != 1 {
		t.Fatal("failed extraction left partial output", err)
	}
}

func TestSnapshotDockerfileSpecificIgnoreAndLinkRefusal(t *testing.T) {
	root := t.TempDir()
	writeProject(t, root, "build/Dockerfile", "FROM scratch\n")
	writeProject(t, root, ".dockerignore", "src/**\n")
	writeProject(t, root, "build/Dockerfile.dockerignore", "ignored\n")
	writeProject(t, root, "src/kept", "kept")
	snapshot, err := Capture(t.Context(), root, "build/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	found := false
	for _, file := range snapshot.Manifest().Files {
		found = found || file.Path == "src/kept"
	}
	if !found {
		t.Fatal("Dockerfile-specific ignore did not override root ignore")
	}
	for _, kind := range []string{"symlink", "hardlink", "directory-symlink"} {
		t.Run(kind, func(t *testing.T) {
			project := t.TempDir()
			writeProject(t, project, "Dockerfile", "FROM scratch")
			writeProject(t, project, "file", "contents")
			switch kind {
			case "symlink":
				err = os.Symlink("file", filepath.Join(project, "alias"))
			case "hardlink":
				err = os.Link(filepath.Join(project, "file"), filepath.Join(project, "alias"))
			case "directory-symlink":
				err = os.Symlink(t.TempDir(), filepath.Join(project, "alias"))
			}
			if err != nil {
				t.Fatal(err)
			}
			if s, err := Capture(t.Context(), project, "Dockerfile"); err == nil {
				_ = s.Close()
				t.Fatal("source link was accepted")
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if s, err := Capture(ctx, root, "build/Dockerfile"); err == nil {
		_ = s.Close()
		t.Fatal("cancelled capture succeeded")
	}
}

func TestManifestRejectsPathsAndLimits(t *testing.T) {
	base := Manifest{PolicyVersion: PolicyVersion, Dockerfile: "Dockerfile", Files: []File{
		{Path: "Dockerfile", Size: 1, SHA256: digest([]byte("x"))},
	}}
	for _, name := range []string{"../escape", "/absolute", "a//b", "a/./b", "C:/drive", "a\\b", "bad\nname", ".env", "weights/model", "file.bin"} {
		t.Run(name, func(t *testing.T) {
			m := Manifest{PolicyVersion: PolicyVersion, Dockerfile: name, Files: []File{{Path: name, SHA256: digest(nil)}}}
			if m.Validate() == nil {
				t.Fatal("unsafe source path was accepted")
			}
		})
	}
	for _, pair := range [][2]string{{"A/file", "a/other"}, {"a", "a/b"}, {"a", "a"}, {"s/Σ", "s/ς"}} {
		m := base
		m.Files = append([]File{}, base.Files...)
		for _, name := range pair {
			m.Files = append(m.Files, File{Path: name, SHA256: digest(nil)})
		}
		slices.SortFunc(m.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
		if m.Validate() == nil {
			t.Fatal("source collision was accepted", pair)
		}
	}
	m := base
	m.Files = []File{{Path: "Dockerfile", Size: MaxFileBytes + 1, SHA256: digest(nil)}}
	if m.Validate() == nil {
		t.Fatal("oversized source file was accepted")
	}
}

func TestSnapshotLongPathsAndOversizedFiles(t *testing.T) {
	root := t.TempDir()
	name := strings.Repeat("a", 120) + "/" + strings.Repeat("b", 120)
	writeProject(t, root, "Dockerfile", "FROM scratch")
	writeProject(t, root, name, "long path")
	snapshot, err := Capture(t.Context(), root, "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	var data bytes.Buffer
	digest, err := snapshot.WriteArchive(t.Context(), &data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Extract(t.Context(), t.TempDir(), snapshot.Manifest(), &data, digest); err != nil {
		t.Fatal("PAX long path did not round trip", err)
	}
	writeProject(t, root, "large", "")
	if err := os.Truncate(filepath.Join(root, "large"), MaxFileBytes+1); err != nil {
		t.Fatal(err)
	}
	if result, err := Capture(t.Context(), root, "Dockerfile"); err == nil {
		_ = result.Close()
		t.Fatal("oversized file was captured")
	}
}

func TestExtractRejectsHostileArchiveAndCleansUp(t *testing.T) {
	manifest := Manifest{PolicyVersion: PolicyVersion, Dockerfile: "Dockerfile", Files: []File{
		{Path: "Dockerfile", Size: 1, SHA256: digest([]byte("x"))},
	}}
	for _, kind := range []string{"traversal", "symlink", "extra", "digest", "pax", "trailing"} {
		t.Run(kind, func(t *testing.T) {
			var data bytes.Buffer
			writer := tar.NewWriter(&data)
			header := &tar.Header{Name: "Dockerfile", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg}
			switch kind {
			case "traversal":
				header.Name = "../escape"
			case "symlink":
				header.Typeflag, header.Linkname, header.Size = tar.TypeSymlink, "/outside", 0
			case "pax":
				header.PAXRecords = map[string]string{"comment": "unsupported"}
			}
			if err := writer.WriteHeader(header); err != nil {
				t.Fatal(err)
			}
			if header.Typeflag == tar.TypeReg {
				_, _ = writer.Write([]byte("x"))
			}
			if kind == "extra" {
				_ = writer.WriteHeader(&tar.Header{Name: "extra", Mode: 0o644, Typeflag: tar.TypeReg})
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if kind == "trailing" {
				data.WriteString("unexpected")
			}
			expected := digest(data.Bytes())
			if kind == "digest" {
				expected = digest(nil)
			}
			parent := t.TempDir()
			if directory, err := Extract(t.Context(), parent, manifest, bytes.NewReader(data.Bytes()), expected); err == nil || directory != "" {
				t.Fatal("hostile archive accepted")
			}
			leftovers, err := os.ReadDir(parent)
			if err != nil || len(leftovers) != 0 {
				t.Fatal("failed extraction left files", err)
			}
		})
	}
}
