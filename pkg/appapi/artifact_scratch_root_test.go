package appapi

import (
	"os"
	"path/filepath"
	"testing"
)

// systemd gives a DynamicUser service its StateDirectory as a symlink into /var/lib/private.
// The real directory must be private; the link itself is fine.
func TestPrivateScratchRootFollowsTheStateDirectoryLink(t *testing.T) {
	base := t.TempDir()
	private := filepath.Join(base, "private", "scratch")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "scratch")
	if err := os.Symlink(filepath.Join("private", "scratch"), link); err != nil {
		t.Fatal(err)
	}
	root, err := privateScratchRoot(link)
	want, _ := filepath.EvalSymlinks(private)
	if err != nil || root != want {
		t.Fatalf("linked private directory: %q %v", root, err)
	}
	if err := os.Chmod(private, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := privateScratchRoot(link); err == nil {
		t.Fatal("a shared directory behind the link was accepted")
	}
	if _, err := privateScratchRoot(filepath.Join(base, "missing")); err == nil {
		t.Fatal("a missing directory was accepted")
	}
}
