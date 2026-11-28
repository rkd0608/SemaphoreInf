package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// releaseOrigin serves the download layout the installer and upgrade share:
// /latest, /<version>/SHA256SUMS and /<version>/sema-app-<version>-<os>-<arch>.
type releaseOrigin struct {
	latest    string
	binaries  map[string][]byte // version -> binary for this platform
	sums      map[string]string // version -> SHA256SUMS override
	downloads atomic.Int32
}

func fakeReleaseBinary(version string) []byte {
	return []byte(fmt.Sprintf("#!/bin/sh\necho 'sema-app %s %s/%s'\n", version, runtime.GOOS, runtime.GOARCH))
}

func (o *releaseOrigin) serve(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			_, _ = fmt.Fprintln(w, o.latest)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		version, file := parts[0], parts[1]
		binary, ok := o.binaries[version]
		if !ok {
			http.NotFound(w, r)
			return
		}
		name := releaseBinaryName(version, runtime.GOOS, runtime.GOARCH)
		switch file {
		case "SHA256SUMS":
			if sums, ok := o.sums[version]; ok {
				_, _ = fmt.Fprint(w, sums)
				return
			}
			_, _ = fmt.Fprintf(w, "%x  %s\n%x  sema-app-%s-plan9-mips\n", sha256.Sum256(binary), name, sha256.Sum256([]byte("other")), version)
		case name:
			o.downloads.Add(1)
			_, _ = w.Write(binary)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func installedFixture(t *testing.T, version string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sema-app")
	if err := os.WriteFile(path, fakeReleaseBinary(version), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func upgradeFixtureOptions(server *httptest.Server, executable, current string) upgradeOptions {
	return upgradeOptions{baseURL: server.URL, executable: executable, current: current, client: server.Client()}
}

func assertBinary(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("binary at %s = %q, want %q", path, got, want)
	}
}

func assertNoUpgradeLeftovers(t *testing.T, executable string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(executable))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("upgrade left files behind: %v", entries)
	}
}

func TestUpgradeReplacesBinaryWithVerifiedLatest(t *testing.T) {
	origin := &releaseOrigin{latest: "v0.2.0", binaries: map[string][]byte{"v0.2.0": fakeReleaseBinary("v0.2.0")}}
	server := origin.serve(t)
	executable := installedFixture(t, "v0.1.0")
	var out bytes.Buffer
	result, err := performUpgrade(upgradeFixtureOptions(server, executable, "v0.1.0"), &out)
	if err != nil {
		t.Fatal(err)
	}
	if result.from != "v0.1.0" || result.to != "v0.2.0" || !result.changed {
		t.Fatalf("result = %+v", result)
	}
	assertBinary(t, executable, fakeReleaseBinary("v0.2.0"))
	info, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v, want 0755", info.Mode().Perm())
	}
	if !strings.Contains(out.String(), "v0.1.0 -> v0.2.0") {
		t.Fatalf("output %q does not name the versions", out.String())
	}
	assertNoUpgradeLeftovers(t, executable)
}

func TestUpgradeRefusesChecksumMismatch(t *testing.T) {
	origin := &releaseOrigin{
		latest:   "v0.2.0",
		binaries: map[string][]byte{"v0.2.0": fakeReleaseBinary("v0.2.0")},
		sums:     map[string]string{"v0.2.0": fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte("tampered")), releaseBinaryName("v0.2.0", runtime.GOOS, runtime.GOARCH))},
	}
	server := origin.serve(t)
	executable := installedFixture(t, "v0.1.0")
	_, err := performUpgrade(upgradeFixtureOptions(server, executable, "v0.1.0"), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v, want a checksum refusal", err)
	}
	assertBinary(t, executable, fakeReleaseBinary("v0.1.0"))
	assertNoUpgradeLeftovers(t, executable)
}

func TestUpgradeRefusesMissingPlatform(t *testing.T) {
	origin := &releaseOrigin{
		latest:   "v0.2.0",
		binaries: map[string][]byte{"v0.2.0": fakeReleaseBinary("v0.2.0")},
		sums:     map[string]string{"v0.2.0": "0000  sema-app-v0.2.0-plan9-mips\n"},
	}
	server := origin.serve(t)
	executable := installedFixture(t, "v0.1.0")
	_, err := performUpgrade(upgradeFixtureOptions(server, executable, "v0.1.0"), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), runtime.GOOS+"-"+runtime.GOARCH) {
		t.Fatalf("err = %v, want a missing-platform refusal", err)
	}
	if origin.downloads.Load() != 0 {
		t.Fatal("upgrade downloaded a binary the release does not list")
	}
}

func TestUpgradeRefusesBinaryReportingAnotherVersion(t *testing.T) {
	origin := &releaseOrigin{latest: "v0.2.0", binaries: map[string][]byte{"v0.2.0": fakeReleaseBinary("v0.3.0")}}
	server := origin.serve(t)
	executable := installedFixture(t, "v0.1.0")
	_, err := performUpgrade(upgradeFixtureOptions(server, executable, "v0.1.0"), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "reports") {
		t.Fatalf("err = %v, want a self-check refusal", err)
	}
	assertBinary(t, executable, fakeReleaseBinary("v0.1.0"))
	assertNoUpgradeLeftovers(t, executable)
}

func TestUpgradeCheckOnlyReportsAndKeepsBinary(t *testing.T) {
	origin := &releaseOrigin{latest: "v0.2.0", binaries: map[string][]byte{"v0.2.0": fakeReleaseBinary("v0.2.0")}}
	server := origin.serve(t)
	executable := installedFixture(t, "v0.1.0")
	opts := upgradeFixtureOptions(server, executable, "v0.1.0")
	opts.check = true
	var out bytes.Buffer
	result, err := performUpgrade(opts, &out)
	if err != nil {
		t.Fatal(err)
	}
	if result.changed || result.to != "v0.2.0" {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(out.String(), "v0.2.0 is available") {
		t.Fatalf("output = %q", out.String())
	}
	assertBinary(t, executable, fakeReleaseBinary("v0.1.0"))
	if origin.downloads.Load() != 0 {
		t.Fatal("--check downloaded the binary")
	}
}

func TestUpgradeAlreadyCurrentDownloadsNothing(t *testing.T) {
	origin := &releaseOrigin{latest: "v0.2.0", binaries: map[string][]byte{"v0.2.0": fakeReleaseBinary("v0.2.0")}}
	server := origin.serve(t)
	executable := installedFixture(t, "v0.2.0")
	var out bytes.Buffer
	result, err := performUpgrade(upgradeFixtureOptions(server, executable, "v0.2.0"), &out)
	if err != nil {
		t.Fatal(err)
	}
	if result.changed {
		t.Fatal("upgrade replaced a current binary")
	}
	if !strings.Contains(out.String(), "already") || origin.downloads.Load() != 0 {
		t.Fatalf("output %q, downloads %d", out.String(), origin.downloads.Load())
	}
}

func TestUpgradeToPinnedVersion(t *testing.T) {
	origin := &releaseOrigin{latest: "v0.3.0", binaries: map[string][]byte{
		"v0.2.0": fakeReleaseBinary("v0.2.0"), "v0.3.0": fakeReleaseBinary("v0.3.0"),
	}}
	server := origin.serve(t)
	executable := installedFixture(t, "v0.1.0")
	opts := upgradeFixtureOptions(server, executable, "v0.1.0")
	opts.version = "v0.2.0"
	if _, err := performUpgrade(opts, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	assertBinary(t, executable, fakeReleaseBinary("v0.2.0"))
}

func TestUpgradeRefusesMalformedLatest(t *testing.T) {
	origin := &releaseOrigin{latest: "../../etc/passwd", binaries: map[string][]byte{}}
	server := origin.serve(t)
	executable := installedFixture(t, "v0.1.0")
	_, err := performUpgrade(upgradeFixtureOptions(server, executable, "v0.1.0"), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("err = %v, want a version refusal", err)
	}
}

func TestUpgradeDownloadOriginRules(t *testing.T) {
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"https://downloads.example.test", true},
		{"https://downloads.example.test/sema/", true},
		{"http://127.0.0.1:8080", true},
		{"http://localhost:8080", true},
		{"http://downloads.example.test", false},
		{"ftp://downloads.example.test", false},
		{"https://user:pass@downloads.example.test", false},
		{"https://downloads.example.test?x=1", false},
		{"", false},
	} {
		_, err := parseDownloadOrigin(tc.url)
		if (err == nil) != tc.ok {
			t.Errorf("parseDownloadOrigin(%q) err = %v, want ok=%v", tc.url, err, tc.ok)
		}
	}
}

func TestUpgradeWithoutOriginExplainsHowToSetOne(t *testing.T) {
	t.Setenv("SEMA_DOWNLOAD_URL", "")
	previous := cliDownloadURL
	cliDownloadURL = ""
	t.Cleanup(func() { cliDownloadURL = previous })
	err := runUpgrade(nil, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "SEMA_DOWNLOAD_URL") {
		t.Fatalf("err = %v, want guidance naming SEMA_DOWNLOAD_URL", err)
	}
}
