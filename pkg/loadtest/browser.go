package loadtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	webrtcclient "github.com/semaphoreinf/platform/apps/clients/webrtc"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/sessionclient"
)

type BrowserOptions struct {
	Executable string
	Listen     string
}

// ExecuteBrowser runs the video fixture probe in one headless browser. The same scheduler
// and settlement report cover WebSocket and WebRTC attempts.
func ExecuteBrowser(ctx context.Context, w Workload, issue GrantIssuer, options BrowserOptions) ([]Result, Generator, error) {
	if issue == nil {
		return nil, Generator{}, errors.New("WebRTC load requires a session grant issuer")
	}
	controls := make([]string, 0, len(w.Probe.Media))
	for _, media := range w.Probe.Media {
		controls = append(controls, media.Text)
	}
	setupTexts := make([]string, 0, len(w.Probe.Setup))
	for _, m := range w.Probe.Setup {
		setupTexts = append(setupTexts, m.Text)
	}
	runner, err := startLoadBrowser(ctx, options)
	if err != nil {
		return nil, Generator{}, err
	}
	start := time.Now()
	results, gen := runSchedule(ctx, w, func(ctx context.Context, r Result, duration time.Duration, action behavior) Result {
		setup, cancel := context.WithTimeout(ctx, time.Duration(w.DialTimeoutS)*time.Second)
		defer cancel()
		deadline, _ := setup.Deadline()
		tries := 0
		return retryBrowserAttemptWith(setup, r, issue, func(_ context.Context, grant string, r Result) Result {
			// Each try gets its own bridge ID: index and attempt, then the retry count.
			job := browserJob{
				ID: (r.Index*2+r.Attempt)*browserRetryStride + tries, Gateway: w.GatewayURL, App: w.App, Grant: grant,
				Previous: r.ReplacementOf, DurationMS: float64(duration) / float64(time.Millisecond), Behavior: action,
				HandshakeMS: max(1, time.Until(deadline).Milliseconds()),
				CadenceMS:   w.Probe.CadenceMS, MaxGapMS: w.Probe.MaxGapMS, Controls: controls, AttachDelayMS: r.AttachDelayMS,
				Setup: setupTexts, Glass: w.Probe.GlassToGlass,
			}
			tries++
			return runner.attempt(ctx, job, r)
		}, !w.NoEdgeRetry)
	})
	closeErr := runner.close()
	if cpu := runner.cpu(); cpu > 0 && gen.CPUPercent != nil {
		*gen.CPUPercent += cpuPercent(cpu, time.Since(start))
		gen.BrowserCPUIncluded = true
		gen.GeneratorBound = gen.GeneratorBound || *gen.CPUPercent > 70
	}
	return results, gen, closeErr
}

// browserRetryStride separates one session's retries in the bridge's job IDs.
const browserRetryStride = 1000

func browserGatewayOrigin(u *url.URL) bool {
	isLoopback := net.ParseIP(u.Hostname()).IsLoopback()
	return (u.Scheme == "https" || (u.Scheme == "http" && isLoopback)) &&
		(u.Path == "" || u.Path == "/") && !u.ForceQuery && u.RawQuery == ""
}

type browserJob struct {
	ID            int      `json:"id"`
	Gateway       string   `json:"gateway"`
	App           string   `json:"app"`
	Grant         string   `json:"grant"`
	Previous      string   `json:"previous,omitempty"`
	DurationMS    float64  `json:"duration_ms"`
	Behavior      behavior `json:"behavior"`
	HandshakeMS   int64    `json:"handshake_ms"`
	CadenceMS     int      `json:"cadence_ms"`
	MaxGapMS      int      `json:"max_gap_ms"`
	Controls      []string `json:"controls"`
	AttachDelayMS int      `json:"attach_delay_ms,omitempty"`
	// Setup texts are sent first when the control channel opens (glass probes).
	Setup []string `json:"setup,omitempty"`
	// Glass reads the burned-in clock stamp from decoded frames (Probe.GlassToGlass).
	Glass bool `json:"glass,omitempty"`
}

type browserReply struct {
	ID int `json:"id"`
	Result
	SendLateness *lateness `json:"send_lateness,omitempty"`
}

type pendingBrowserAttempt struct {
	result   chan browserReply
	progress browserReply
}

type loadBrowser struct {
	ctx     context.Context
	cancel  context.CancelFunc
	address string
	dir     string
	server  *http.Server
	cmd     *exec.Cmd
	done    chan struct{}
	ready   chan struct{}
	started sync.Once
	jobs    chan browserJob
	mu      sync.Mutex
	pending map[int]*pendingBrowserAttempt
}

func findLoadBrowser(executable string) (string, error) {
	if executable != "" {
		if path, err := exec.LookPath(executable); err == nil {
			return path, nil
		}
		return "", errors.New("specified browser executable is unavailable")
	}
	for _, candidate := range []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "google-chrome", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(candidate); err == nil {
			return path, nil
		}
	}
	return "", errors.New("WebRTC load requires Chrome or Chromium; use --browser to select it")
}

func startLoadBrowser(ctx context.Context, options BrowserOptions) (*loadBrowser, error) {
	executable, err := findLoadBrowser(options.Executable)
	if err != nil {
		return nil, err
	}
	host, _, err := net.SplitHostPort(options.Listen)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("browser bridge must bind a numeric loopback address")
	}
	listen, err := net.Listen("tcp", options.Listen)
	if err != nil {
		return nil, fmt.Errorf("listen for browser bridge: %w", err)
	}
	profile, err := os.MkdirTemp("", "sema-load-browser-")
	if err != nil {
		_ = listen.Close()
		return nil, err
	}
	run, stop := context.WithCancel(ctx)
	b := &loadBrowser{
		ctx: run, cancel: stop, address: listen.Addr().String(), dir: profile, done: make(chan struct{}),
		ready: make(chan struct{}), jobs: make(chan browserJob), pending: make(map[int]*pendingBrowserAttempt),
	}
	b.server = &http.Server{Handler: b, ReadHeaderTimeout: 3 * time.Second, MaxHeaderBytes: 16 << 10}
	go func() { _ = b.server.Serve(listen) }()
	b.cmd = exec.Command(executable, "--headless=new", "--user-data-dir="+profile,
		"--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-background-timer-throttling",
		"--disable-renderer-backgrounding", "--autoplay-policy=no-user-gesture-required", "--mute-audio", "http://"+b.address+"/")
	b.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	b.cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TMPDIR=" + os.Getenv("TMPDIR"), "LANG=" + os.Getenv("LANG")}
	if err := b.cmd.Start(); err != nil {
		stop()
		_ = b.server.Close()
		_ = os.RemoveAll(profile)
		return nil, errors.New("could not start browser load generator")
	}
	go func() {
		_ = b.cmd.Wait()
		close(b.done)
	}()
	setup, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	select {
	case <-b.ready:
		return b, nil
	case <-b.done:
	case <-setup.Done():
	}
	_ = b.close()
	return nil, errors.New("browser did not connect to the loopback load bridge")
}

func (b *loadBrowser) close() error {
	b.cancel()
	_ = b.server.Close()
	pid := b.cmd.Process.Pid
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return errors.New("could not stop the browser process group")
	}
	timeout := time.NewTimer(4 * time.Second)
	defer timeout.Stop()
	select {
	case <-b.done:
	case <-timeout.C:
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-b.done
	}
	// Headless Chromium can exit before subprocesses finish shutting down.
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	return os.RemoveAll(b.dir)
}

func (b *loadBrowser) cpu() time.Duration {
	if b.cmd.ProcessState == nil {
		return 0
	}
	return b.cmd.ProcessState.UserTime() + b.cmd.ProcessState.SystemTime()
}

func (b *loadBrowser) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != b.address {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><meta charset=utf-8><title>Semaphore load probe</title><script type=module src=/load.mjs></script><body>")
	case r.Method == http.MethodGet && (r.URL.Path == "/load.mjs" || r.URL.Path == "/session.mjs" || r.URL.Path == "/fixture.mjs"):
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		data, _ := webrtcclient.Assets.ReadFile(strings.TrimPrefix(r.URL.Path, "/"))
		_, _ = w.Write(data)
	case r.Method == http.MethodPost && r.Header.Get("Origin") == "http://"+b.address &&
		r.Header.Get("Sec-Fetch-Site") == "same-origin":
		b.serveBrowserJob(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (b *loadBrowser) serveBrowserJob(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/next":
		b.started.Do(func() { close(b.ready) })
		select {
		case <-b.ctx.Done():
			w.WriteHeader(http.StatusGone)
		case <-r.Context().Done():
		case job := <-b.jobs:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(job)
		}
	case "/admitted", "/result":
		var reply browserReply
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&reply) != nil {
			http.Error(w, "invalid browser report", http.StatusBadRequest)
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if pending := b.pending[reply.ID]; pending != nil {
			if r.URL.Path == "/admitted" {
				if appcontrol.ValidSessionID(reply.SessionID) {
					pending.progress = reply
				}
			} else {
				select {
				case pending.result <- reply:
				default:
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (b *loadBrowser) attempt(ctx context.Context, job browserJob, r Result) Result {
	pending := &pendingBrowserAttempt{result: make(chan browserReply, 1)}
	b.mu.Lock()
	b.pending[job.ID] = pending
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.pending, job.ID)
		b.mu.Unlock()
	}()
	deadline, cancel := context.WithTimeout(ctx, time.Duration(job.HandshakeMS)*time.Millisecond+
		time.Duration(job.DurationMS*float64(time.Millisecond))+5*time.Second)
	defer cancel()
	select {
	case b.jobs <- job:
	case <-b.done:
		return r.finish(OutcomeConnectError, "browser process exited")
	case <-deadline.Done():
		return r.finish(OutcomeConnectError, "browser dispatch wait interrupted")
	}
	select {
	case reply := <-pending.result:
		return applyBrowserReply(r, reply)
	case <-b.done:
	case <-deadline.Done():
	}
	b.mu.Lock()
	progress := pending.progress
	b.mu.Unlock()
	r.SessionID, r.RequestedAt, r.AdmittedAt = progress.SessionID, progress.RequestedAt, progress.AdmittedAt
	r.QueueWaitMS = progress.QueueWaitMS
	return r.finish(OutcomeConnectError, "browser result wait interrupted")
}

func applyBrowserReply(r Result, reply browserReply) Result {
	result := reply.Result
	result.Index, result.Attempt, result.ScheduledAt = r.Index, r.Attempt, r.ScheduledAt
	result.ArrivalLatenessMS = r.ArrivalLatenessMS
	result.AttachDelayMS = r.AttachDelayMS
	result.ReplacementOf = r.ReplacementOf
	if result.Outcome != OutcomePlannedDrop {
		result.PlannedSeconds = r.PlannedSeconds
	}
	result.sendLateness = reply.SendLateness
	if result.EndedAt.IsZero() {
		result.EndedAt = time.Now()
	}
	return result
}

// retryBrowserAttempt runs one browser session attempt with a fresh one-use grant. A refusal
// before any session existed uses the bounded ADR-095 recovery schedule; a capacity
// refusal is retried after its Retry-After while ctx's deadline allows (ADR-090). The queue
// wait covers every attempt.
func retryBrowserAttempt(ctx context.Context, r Result, issue GrantIssuer, attempt func(context.Context, string, Result) Result) Result {
	return retryBrowserAttemptWith(ctx, r, issue, attempt, true)
}

// retryBrowserAttemptWith is retryBrowserAttempt with the ADR-095 retry on or off (off only
// for comparison runs, Workload.NoEdgeRetry).
func retryBrowserAttemptWith(ctx context.Context, r Result, issue GrantIssuer, attempt func(context.Context, string, Result) Result, edgeRetry bool) Result {
	first := time.Now()
	retries, edgeRetries := 0, 0
	edge := sessionclient.DefaultUpgradeRetry()
	var firstEdgeRefusal time.Time
	for {
		grant, err := issue(ctx)
		if err != nil {
			return r.finish(OutcomeConnectError, "session grant issuance failed")
		}
		result := attempt(ctx, grant, r)
		result.CapacityRetries, result.EdgeRetries = retries, edgeRetries
		deadline, ok := ctx.Deadline()
		var wait time.Duration
		switch {
		case edgeRetry && browserEdgeRefusal(result):
			if firstEdgeRefusal.IsZero() {
				firstEdgeRefusal = time.Now()
			}
			left := time.Duration(0)
			if ok {
				left = time.Until(deadline)
			}
			next, fits := edge.Next(edgeRetries, time.Since(firstEdgeRefusal), time.Duration(result.RetryAfterMS)*time.Millisecond, left)
			if !fits {
				return finishBrowserAttempt(result, first, retries+edgeRetries)
			}
			edgeRetries++
			wait = next
		default:
			wait = time.Duration(result.RetryAfterMS) * time.Millisecond
			if result.Outcome != OutcomeRefused || wait <= 0 || !ok || time.Until(deadline) <= wait {
				return finishBrowserAttempt(result, first, retries+edgeRetries)
			}
			retries++
		}
		select {
		case <-ctx.Done():
			return result
		case <-time.After(wait):
		}
	}
}

// browserEdgeRefusal is a browser admission refused 502 or 503 with no session and no
// capacity code: no session exists, so a fresh grant may try again (ADR-095).
func browserEdgeRefusal(r Result) bool {
	return r.Outcome == OutcomeRefused && r.SessionID == "" &&
		(r.AdmissionStatus == http.StatusBadGateway || r.AdmissionStatus == http.StatusServiceUnavailable) &&
		r.Reason == fmt.Sprintf("HTTP %d", r.AdmissionStatus)
}

// finishBrowserAttempt reports the queue wait from the first attempt once any retry happened.
func finishBrowserAttempt(result Result, first time.Time, retried int) Result {
	if retried > 0 && !result.AdmittedAt.IsZero() {
		result.RequestedAt = first
		result.QueueWaitMS = ms(result.AdmittedAt.Sub(first))
	}
	return result
}
