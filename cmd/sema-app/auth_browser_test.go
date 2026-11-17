package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// BROWSER selects the program that opens sign-in, as many CLIs allow. The URL is one argument
// and no shell runs, so URL characters cannot change the command.
func TestCLIAuthBrowserHonorsBROWSER(t *testing.T) {
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	browser := filepath.Join(dir, "browser")
	script := "#!/bin/sh\nprintf '%s|%s' \"$#\" \"$1\" > " + seen + "\n"
	if err := os.WriteFile(browser, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BROWSER", browser)
	target := "https://api.sema.localhost:8443/v1/auth/cli/login?a=1&b=$(id);x"
	if err := openCLIAuthBrowser(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, _ := os.ReadFile(seen)
		if strings.HasPrefix(string(raw), "1|") {
			if string(raw) != "1|"+target {
				t.Fatalf("browser received %q", raw)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("BROWSER program was not run")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCLIAuthBrowserRefusesARelativeBROWSER(t *testing.T) {
	t.Setenv("BROWSER", "chrome --flag")
	if err := openCLIAuthBrowser(t.Context(), "https://example.test/"); err == nil {
		t.Fatal("a relative BROWSER with arguments was run")
	}
}
