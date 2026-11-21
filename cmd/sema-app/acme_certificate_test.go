package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestACMECertificateRefusesUnsafeInputs(t *testing.T) {
	private := t.TempDir()
	if err := os.Chmod(private, 0o700); err != nil {
		t.Fatal(err)
	}
	shared := t.TempDir()
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	ok := []string{
		"--hostname", "w0-1.turn.example.test", "--route53-zone-id", "Z0123", "--cert-out",
		filepath.Join(private, "cert.pem"), "--key-out", filepath.Join(private, "key.pem"),
	}
	for name, args := range map[string][]string{
		"missing hostname": ok[2:],
		"shared key dir":   append(append([]string{}, ok[:6]...), "--key-out", filepath.Join(shared, "key.pem")),
		"other directory":  append(append([]string{}, ok...), "--directory", "https://acme.example.test/directory"),
		"extra argument":   append(append([]string{}, ok...), "stray"),
	} {
		err := runACMECertificate(args)
		if err == nil || strings.Contains(err.Error(), "acme") && name == "other directory" && !strings.Contains(err.Error(), "--directory") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(shared, "key.pem")); err == nil {
		t.Fatal("a key was written to a shared directory")
	}
}
