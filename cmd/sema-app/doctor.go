package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appauth"
)

type doctorOptions struct {
	origin string
	ports  []int
	// defaultPorts is set when no --port was given: busy defaults then warn instead of fail.
	defaultPorts bool
	gpu          bool
}

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

const doctorProbeTimeout = 5 * time.Second

func runDoctor(args []string, out io.Writer) error {
	var opts doctorOptions
	flags := flag.NewFlagSet("sema-app doctor", flag.ContinueOnError)
	flags.StringVar(&opts.origin, "origin", "", "hosted HTTPS origin (defaults to SEMA_API_URL when HTTPS)")
	flags.BoolVar(&opts.gpu, "gpu", false, "check NVIDIA GPU visibility with nvidia-smi")
	jsonOutput := flags.Bool("json", false, "write machine-readable checks")
	output := jsonOutputFlag(flags)
	flags.Func("port", "loopback TCP port to check (repeatable, defaults to 8080 and 8097)", func(raw string) error {
		port, err := strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			return usageError("port must be an integer from 1 to 65535")
		}
		if !slices.Contains(opts.ports, port) {
			opts.ports = append(opts.ports, port)
		}
		return nil
	})
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usageError("doctor accepts options only")
	}
	if len(opts.ports) == 0 {
		opts.ports = []int{8080, 8097}
		opts.defaultPorts = true
	}
	if opts.origin == "" {
		opts.origin = apiBase()
		if parsed, err := url.Parse(opts.origin); err == nil && parsed.Scheme == "http" &&
			(parsed.Hostname() == "localhost" || net.ParseIP(parsed.Hostname()).IsLoopback()) {
			opts.origin = ""
		}
	}
	if opts.origin != "" && !appauth.HTTPSOrigin(opts.origin) {
		return usageError("doctor requires an exact hosted HTTPS origin for its API check")
	}
	client := hostedHTTPClient()
	defer client.CloseIdleConnections()
	checks := checkDoctor(context.Background(), opts, os.Getenv("SEMA_API_KEY"), client, osCLICredentials{})
	if *jsonOutput || *output {
		if err := json.NewEncoder(out).Encode(struct {
			Checks []doctorCheck `json:"checks"`
		}{Checks: checks}); err != nil {
			return err
		}
	} else if m := writerMode(out); m.Interactive {
		if _, err := fmt.Fprintln(out, strings.Join(doctorScreen(m, checks), "\n")); err != nil {
			return err
		}
	} else {
		for _, check := range checks {
			if _, err := fmt.Fprintf(out, "%-4s %-13s %s\n", strings.ToUpper(check.Status), check.Name, check.Detail); err != nil {
				return err
			}
		}
	}
	if slices.ContainsFunc(checks, func(check doctorCheck) bool { return check.Status == "fail" }) {
		return errors.New("one or more doctor checks failed")
	}
	return nil
}

func checkDoctor(ctx context.Context, opts doctorOptions, apiKey string, client *http.Client, credentials cliCredentialStore) []doctorCheck {
	checks := []doctorCheck{checkExecutable(), checkDocker(ctx)}
	for _, port := range opts.ports {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", addr)
		if err != nil {
			if opts.defaultPorts {
				// sema-app run moves to a free port by itself, so a busy default is not a failure.
				checks = append(checks, doctorCheck{"port", "warn", addr + " is in use; sema-app run will use a free port instead"})
				continue
			}
			checks = append(checks, doctorCheck{"port", "fail", addr + " could not be bound. Stop the current listener or choose another port"})
			continue
		}
		if err := listener.Close(); err != nil {
			checks = append(checks, doctorCheck{"port", "fail", addr + " probe could not be closed"})
			continue
		}
		checks = append(checks, doctorCheck{"port", "pass", addr + " is available"})
	}
	if opts.gpu {
		checks = append(checks, checkGPU(ctx))
	} else {
		checks = append(checks, doctorCheck{"gpu", "skip", "use --gpu to check NVIDIA device visibility"})
	}
	if opts.origin == "" {
		return append(checks, doctorCheck{"hosted-api", "skip", "set --origin to check the hosted HTTPS API"},
			doctorCheck{"identity", "skip", "no hosted origin selected"})
	}
	hosted := checkHostedAPI(ctx, client, opts.origin)
	checks = append(checks, hosted)
	if hosted.Status != "pass" {
		return append(checks, doctorCheck{"identity", "skip", "hosted API check failed"})
	}
	return append(checks, checkDoctorIdentity(ctx, client, credentials, opts.origin, apiKey))
}

func checkExecutable() doctorCheck {
	path, err := os.Executable()
	if err != nil {
		return doctorCheck{"binary", "fail", "running binary path is unavailable"}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return doctorCheck{"binary", "fail", "running binary is missing or no longer executable"}
	}
	platform := cliPlatform()
	switch platform {
	case "darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64":
		return doctorCheck{"binary", "pass", cliVersion + " " + platform}
	default:
		return doctorCheck{"binary", "fail", platform + " is outside the release targets"}
	}
}

func doctorCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, doctorProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

func checkDocker(ctx context.Context) doctorCheck {
	out, err := doctorCommand(ctx, "docker", "version", "--format", "{{.Server.Os}}/{{.Server.Arch}}")
	if errors.Is(err, exec.ErrNotFound) {
		return doctorCheck{"docker", "fail", "Docker CLI is missing from PATH"}
	}
	if err != nil {
		return doctorCheck{"docker", "fail", "Docker daemon is unavailable in the current context"}
	}
	switch strings.TrimSpace(string(out)) {
	case "linux/amd64":
		return doctorCheck{"docker", "pass", "linux/amd64 daemon is reachable"}
	case "linux/arm64":
		return doctorCheck{"docker", "pass", "linux/arm64 daemon is reachable. Running linux/amd64 images requires emulation"}
	default:
		return doctorCheck{"docker", "fail", "Docker daemon did not report linux/amd64 or linux/arm64"}
	}
}

func checkGPU(ctx context.Context) doctorCheck {
	out, err := doctorCommand(ctx, "nvidia-smi", "--query-gpu=index", "--format=csv,noheader,nounits")
	if errors.Is(err, exec.ErrNotFound) {
		return doctorCheck{"gpu", "fail", "nvidia-smi is missing from PATH"}
	}
	if err != nil {
		return doctorCheck{"gpu", "fail", "nvidia-smi could not query visible NVIDIA devices"}
	}
	seen := map[int]bool{}
	for line := range strings.Lines(string(out)) {
		if index, err := strconv.Atoi(strings.TrimSpace(line)); err == nil && index >= 0 {
			seen[index] = true
		}
	}
	if len(seen) == 0 {
		return doctorCheck{"gpu", "fail", "no NVIDIA devices reported"}
	}
	return doctorCheck{"gpu", "pass", fmt.Sprintf("%d visible NVIDIA device(s)", len(seen))}
}

func checkHostedAPI(ctx context.Context, client *http.Client, origin string) doctorCheck {
	ctx, cancel := context.WithTimeout(ctx, doctorProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+appauth.SessionPath, nil)
	if err != nil {
		return doctorCheck{"hosted-api", "fail", "could not construct hosted API request"}
	}
	resp, err := client.Do(req)
	if err != nil {
		return doctorCheck{"hosted-api", "fail", "could not reach the hosted HTTPS API. Check DNS, TLS, and ingress"}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized {
		return doctorCheck{"hosted-api", "fail", fmt.Sprintf("session endpoint returned HTTP %d without credentials. Expected HTTP 401", resp.StatusCode)}
	}
	var response struct {
		OK    *bool  `json:"ok"`
		Error string `json:"error"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &response) != nil || response.OK == nil || *response.OK || response.Error == "" {
		return doctorCheck{"hosted-api", "fail", "HTTPS origin returned an unexpected authentication response"}
	}
	return doctorCheck{"hosted-api", "pass", "hosted HTTPS session endpoint is reachable"}
}

func checkDoctorIdentity(ctx context.Context, client *http.Client, credentials cliCredentialStore, origin, apiKey string) doctorCheck {
	if apiKey != "" {
		kind := "scoped service key"
		value, ok := strings.CutPrefix(apiKey, "svc_test_")
		if ok {
			kind = "realtime test key (free CPU fakes only)"
		} else {
			value, ok = strings.CutPrefix(apiKey, "svc_")
		}
		if _, err := hex.DecodeString(value); !ok || len(value) != 64 || err != nil {
			return doctorCheck{"identity", "fail", "hosted SEMA_API_KEY must be a scoped organization service key"}
		}
		return doctorCheck{"identity", "skip", kind + " configured. Permissions are checked on organization requests"}
	}
	ctx, cancel := context.WithTimeout(ctx, doctorProbeTimeout)
	defer cancel()
	token, err := credentials.load(ctx, origin)
	if errors.Is(err, errNoCLICredential) {
		return doctorCheck{"identity", "skip", "no saved human session. Run sema-app auth login if needed"}
	}
	if err != nil {
		return doctorCheck{"identity", "fail", "could not read a session from the OS credential store"}
	}
	if !appauth.ValidCLIToken(token) {
		return doctorCheck{"identity", "fail", "saved human session has an invalid format"}
	}
	if err := authRequest(ctx, client, http.MethodGet, origin+appauth.SessionPath, token, nil, nil); err != nil {
		return doctorCheck{"identity", "fail", err.Error() + ". Run sema-app auth login if the session expired"}
	}
	return doctorCheck{"identity", "pass", "saved human session is active"}
}
