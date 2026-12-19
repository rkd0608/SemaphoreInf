package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStartupCacheRoundTrip(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{
		"triton/abc/kernel.cubin":    "cubin bytes",
		"torchinductor/fx/graph.pkl": "graph",
		"flashinfer/lock":            "",
		startupCacheManifestName:     "spoofed manifest is not captured",
	})
	if err := os.Chmod(filepath.Join(src, "triton/abc/kernel.cubin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "empty/dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A link the app planted must never be followed out of the cache.
	if err := os.Symlink("/etc/hosts", filepath.Join(src, "escape")); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	m, err := CaptureStartupCache(context.Background(), src, &archive, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 3 || m.ContentBytes != int64(len("cubin bytes")+len("graph")) {
		t.Fatalf("manifest %+v", m)
	}
	dst := t.TempDir()
	got, err := ExtractStartupCache(context.Background(), bytes.NewReader(archive.Bytes()), dst, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if d1, _ := m.Digest(); func() string { d2, _ := got.Digest(); return d2 }() != d1 {
		t.Fatal("manifest changed in transit")
	}
	body, err := os.ReadFile(filepath.Join(dst, "triton/abc/kernel.cubin"))
	if err != nil || string(body) != "cubin bytes" {
		t.Fatalf("restored %q %v", body, err)
	}
	for name, want := range map[string]os.FileMode{
		".": 0o777, "triton/abc": 0o777, "triton/abc/kernel.cubin": 0o777, "torchinductor/fx/graph.pkl": 0o666, "empty/dir": 0o777,
	} {
		info, err := os.Stat(filepath.Join(dst, name))
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s mode %v %v, want %v", name, info.Mode().Perm(), err, want)
		}
	}
	for _, absent := range []string{"escape", startupCacheManifestName} {
		if _, err := os.Lstat(filepath.Join(dst, absent)); !os.IsNotExist(err) {
			t.Errorf("%s restored", absent)
		}
	}
}

func TestStartupCacheCaptureRefusesOversize(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{"a": "12345", "b": "67890"})
	var archive bytes.Buffer
	if _, err := CaptureStartupCache(context.Background(), src, &archive, 9); !errors.Is(err, ErrStartupCacheTooLarge) {
		t.Fatalf("got %v", err)
	}
	if archive.Len() != 0 {
		t.Fatal("an oversized cache must write nothing")
	}
}

func TestStartupCacheExtractRefusesTampering(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{"a/b": "payload"})
	var archive bytes.Buffer
	if _, err := CaptureStartupCache(context.Background(), src, &archive, 1<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := ExtractStartupCache(context.Background(), bytes.NewReader(archive.Bytes()), t.TempDir(), 3); !errors.Is(err, ErrStartupCacheTooLarge) {
		t.Fatalf("limit: %v", err)
	}
	cases := map[string]func(tw *tar.Writer){
		"no manifest": func(tw *tar.Writer) { _ = writeTarFile(tw, "a", 1, 0o644, bytes.NewReader([]byte("x"))) },
		"traversal": func(tw *tar.Writer) {
			manifest := `{"format_version":1,"files":[{"path":"../x","size":1,"sha256":"` + sha("x") + `"}],"content_bytes":1}`
			_ = writeTarFile(tw, startupCacheManifestName, int64(len(manifest)), 0o644, bytes.NewReader([]byte(manifest)))
			_ = writeTarFile(tw, "../x", 1, 0o644, bytes.NewReader([]byte("x")))
		},
		"wrong hash": func(tw *tar.Writer) {
			manifest := `{"format_version":1,"files":[{"path":"x","size":1,"sha256":"` + sha("y") + `"}],"content_bytes":1}`
			_ = writeTarFile(tw, startupCacheManifestName, int64(len(manifest)), 0o644, bytes.NewReader([]byte(manifest)))
			_ = writeTarFile(tw, "x", 1, 0o644, bytes.NewReader([]byte("x")))
		},
		"unlisted file": func(tw *tar.Writer) {
			manifest := `{"format_version":1,"files":[],"content_bytes":0}`
			_ = writeTarFile(tw, startupCacheManifestName, int64(len(manifest)), 0o644, bytes.NewReader([]byte(manifest)))
			_ = writeTarFile(tw, "x", 1, 0o644, bytes.NewReader([]byte("x")))
		},
		"symlink": func(tw *tar.Writer) {
			manifest := `{"format_version":1,"files":[],"content_bytes":0}`
			_ = writeTarFile(tw, startupCacheManifestName, int64(len(manifest)), 0o644, bytes.NewReader([]byte(manifest)))
			_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: "l", Linkname: "/etc/passwd"})
		},
		"missing file": func(tw *tar.Writer) {
			manifest := `{"format_version":1,"files":[{"path":"x","size":1,"sha256":"` + sha("x") + `"}],"content_bytes":1}`
			_ = writeTarFile(tw, startupCacheManifestName, int64(len(manifest)), 0o644, bytes.NewReader([]byte(manifest)))
		},
		"old format": func(tw *tar.Writer) {
			manifest := `{"format_version":0,"files":[],"content_bytes":0}`
			_ = writeTarFile(tw, startupCacheManifestName, int64(len(manifest)), 0o644, bytes.NewReader([]byte(manifest)))
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			zw, _ := zstd.NewWriter(&buf)
			tw := tar.NewWriter(zw)
			build(tw)
			_ = tw.Close()
			_ = zw.Close()
			dst := t.TempDir()
			if _, err := ExtractStartupCache(context.Background(), &buf, dst, 1<<20); err == nil {
				t.Fatal("accepted")
			}
			if _, err := os.Lstat(filepath.Join(filepath.Dir(dst), "x")); err == nil {
				t.Fatal("wrote outside the cache")
			}
		})
	}
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// A file name extraction would refuse is left out of the capture, so the archive a replica
// registers always restores.
func TestStartupCacheCaptureSkipsNamesExtractionRefuses(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{"ok/kernel": "k", `bad\name`: "x", `bad\dir/inner`: "y"})
	var archive bytes.Buffer
	m, err := CaptureStartupCache(context.Background(), src, &archive, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "ok/kernel" {
		t.Fatalf("captured %+v", m.Files)
	}
	if _, err := ExtractStartupCache(context.Background(), bytes.NewReader(archive.Bytes()), t.TempDir(), 1<<20); err != nil {
		t.Fatalf("the captured archive must restore: %v", err)
	}
}
