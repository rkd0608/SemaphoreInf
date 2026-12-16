package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// cliDownloadURL is the release origin baked in by tools/build_cli_release.py --download-url.
// SEMA_DOWNLOAD_URL overrides it. The origin serves /latest, /<version>/SHA256SUMS and
// /<version>/sema-app-<version>-<os>-<arch>, the same layout install.sh reads.
var cliDownloadURL = ""

const (
	maxReleaseBinaryBytes = 512 << 20
	maxReleaseTextBytes   = 64 << 10
	upgradeDownloadLimit  = 10 * time.Minute
	upgradeSelfCheckLimit = 15 * time.Second
)

// releaseVersionPattern matches tools/build_cli_release.py's VERSION_PATTERN.
var releaseVersionPattern = regexp.MustCompile(
	`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)` +
		`(-[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*)?(\+[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*)?$`)

type upgradeOptions struct {
	baseURL    string
	version    string // target version; empty means the origin's latest
	check      bool
	executable string
	current    string
	client     *http.Client
}

type upgradeResult struct {
	from    string
	to      string
	changed bool
}

func releaseBinaryName(version, goos, goarch string) string {
	return fmt.Sprintf("sema-app-%s-%s-%s", version, goos, goarch)
}

func runUpgrade(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app upgrade", flag.ContinueOnError)
	flags.SetOutput(out)
	check := flags.Bool("check", false, "report whether a newer version exists without installing it")
	version := flags.String("version", "", "install this exact version instead of the latest")
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usageError("usage: sema-app upgrade [--check] [--version vX.Y.Z]")
	}
	base := strings.TrimSpace(os.Getenv("SEMA_DOWNLOAD_URL"))
	if base == "" {
		base = cliDownloadURL
	}
	if base == "" {
		return errors.New("this build has no download origin; set SEMA_DOWNLOAD_URL to the release origin, or reinstall with the install script")
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate the running sema-app: %w", err)
	}
	if executable, err = filepath.EvalSymlinks(executable); err != nil {
		return fmt.Errorf("resolve the running sema-app: %w", err)
	}
	_, err = performUpgrade(upgradeOptions{
		baseURL: base, version: *version, check: *check, executable: executable,
		current: cliVersion, client: &http.Client{Timeout: upgradeDownloadLimit},
	}, out)
	return err
}

// performUpgrade installs a verified release over opts.executable. The binary is written next
// to the executable, checked against SHA256SUMS, asked for its own version, and only then
// renamed into place, so a failure at any step leaves the installed binary unchanged.
func performUpgrade(opts upgradeOptions, out io.Writer) (upgradeResult, error) {
	origin, err := parseDownloadOrigin(opts.baseURL)
	if err != nil {
		return upgradeResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), upgradeDownloadLimit)
	defer cancel()
	target := opts.version
	if target == "" {
		latest, err := fetchReleaseText(ctx, opts.client, origin.JoinPath("latest"))
		if err != nil {
			return upgradeResult{}, fmt.Errorf("read the latest version: %w", err)
		}
		target = strings.TrimSpace(latest)
	}
	if !releaseVersionPattern.MatchString(target) {
		return upgradeResult{}, fmt.Errorf("the release origin named an invalid version %q", target)
	}
	result := upgradeResult{from: opts.current, to: target}
	if target == opts.current {
		_, err := fmt.Fprintf(out, "sema-app %s is already installed\n", target)
		return result, err
	}
	if opts.check {
		_, err := fmt.Fprintf(out, "sema-app %s is available (installed: %s). Run sema-app upgrade to install it.\n", target, opts.current)
		return result, err
	}
	name := releaseBinaryName(target, runtime.GOOS, runtime.GOARCH)
	sums, err := fetchReleaseText(ctx, opts.client, origin.JoinPath(target, "SHA256SUMS"))
	if err != nil {
		return result, fmt.Errorf("read the %s checksums: %w", target, err)
	}
	want, err := releaseChecksum(sums, name)
	if err != nil {
		return result, err
	}
	m := writerMode(out)
	var spin *term.Spinner
	started := time.Now()
	if m.Interactive {
		_ = term.Println(out, m.Header("upgrade", m.Text(opts.current+" → "+target))+"\n")
		spin = m.Spin(out, "Downloading "+runtime.GOOS+"/"+runtime.GOARCH)
	}
	if err := replaceWithRelease(ctx, opts, origin.JoinPath(target, name), want, target); err != nil {
		if spin != nil {
			spin.Stop(m.Render(term.Step{Glyph: term.GlyphFail, Label: "Upgrade", Detail: "the installed sema-app is unchanged", Elapsed: time.Since(started)}))
		}
		return result, err
	}
	result.changed = true
	if spin != nil {
		size := ""
		if info, err := os.Stat(opts.executable); err == nil {
			size = " · " + byteSize(info.Size())
		}
		spin.Stop(strings.Join([]string{
			m.Render(term.Step{Glyph: term.GlyphDone, Label: "Download", Detail: runtime.GOOS + "/" + runtime.GOARCH + size, Elapsed: time.Since(started)}),
			m.Render(term.Step{Glyph: term.GlyphDone, Label: "Verify", Detail: "SHA256SUMS matches · binary reports " + target}),
			m.Render(term.Step{Glyph: term.GlyphDone, Label: "Install", Detail: opts.executable}),
		}, "\n"))
		return result, nil
	}
	_, err = fmt.Fprintf(out, "Upgraded sema-app %s -> %s at %s\n", opts.current, target, opts.executable)
	return result, err
}

func replaceWithRelease(ctx context.Context, opts upgradeOptions, source *url.URL, want, version string) error {
	staged, err := os.CreateTemp(filepath.Dir(opts.executable), ".sema-app-upgrade-*")
	if err != nil {
		return fmt.Errorf("stage the new binary next to %s: %w", opts.executable, err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(staged.Name())
		}
	}()
	got, err := downloadRelease(ctx, opts.client, source, staged)
	if closeErr := staged.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("download %s: %w", source.Path, err)
	}
	if got != want {
		return fmt.Errorf("checksum mismatch for %s: the download does not match SHA256SUMS; nothing was installed", filepath.Base(source.Path))
	}
	if err := os.Chmod(staged.Name(), 0o755); err != nil {
		return fmt.Errorf("make the new binary executable: %w", err)
	}
	if err := selfCheckRelease(ctx, staged.Name(), version); err != nil {
		return err
	}
	if err := os.Rename(staged.Name(), opts.executable); err != nil {
		return fmt.Errorf("install the new binary at %s: %w", opts.executable, err)
	}
	keep = true
	return nil
}

func selfCheckRelease(ctx context.Context, path, version string) error {
	ctx, cancel := context.WithTimeout(ctx, upgradeSelfCheckLimit)
	defer cancel()
	output, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return fmt.Errorf("the downloaded %s binary did not run on this machine: %w", version, err)
	}
	want := fmt.Sprintf("sema-app %s %s", version, cliPlatform())
	if got := strings.TrimSpace(string(output)); got != want {
		return fmt.Errorf("the downloaded binary reports %q, want %q; nothing was installed", got, want)
	}
	return nil
}

// releaseChecksum finds name's digest in a SHA256SUMS file ("<hex>  <name>" per line).
func releaseChecksum(sums, name string) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(sums))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			if decoded, err := hex.DecodeString(fields[0]); err != nil || len(decoded) != sha256.Size {
				return "", fmt.Errorf("SHA256SUMS has a malformed digest for %s", name)
			}
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("this release has no build for %s-%s", runtime.GOOS, runtime.GOARCH)
}

// parseDownloadOrigin accepts https, or http only on a loopback host for local testing.
func parseDownloadOrigin(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("invalid download origin %q", raw)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("the download origin must not carry credentials, a query or a fragment")
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		host := parsed.Hostname()
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, fmt.Errorf("the download origin must use https (http is allowed only on loopback)")
		}
	default:
		return nil, fmt.Errorf("the download origin must use https")
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, "/")
	return parsed, nil
}

func releaseGet(ctx context.Context, client *http.Client, source *url.URL) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.String(), nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, fmt.Errorf("%s answered %s", source.Path, response.Status)
	}
	return response, nil
}

func fetchReleaseText(ctx context.Context, client *http.Client, source *url.URL) (string, error) {
	response, err := releaseGet(ctx, client, source)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxReleaseTextBytes+1))
	if err != nil {
		return "", err
	}
	if len(body) > maxReleaseTextBytes {
		return "", fmt.Errorf("%s is larger than expected", source.Path)
	}
	return string(body), nil
}

func downloadRelease(ctx context.Context, client *http.Client, source *url.URL, dest io.Writer) (string, error) {
	response, err := releaseGet(ctx, client, source)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(dest, hash), io.LimitReader(response.Body, maxReleaseBinaryBytes+1))
	if err != nil {
		return "", err
	}
	if written > maxReleaseBinaryBytes {
		return "", errors.New("the binary is larger than any release should be")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
