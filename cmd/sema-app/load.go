package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/loadtest"
)

func runLoad(args []string) error {
	flags := flag.NewFlagSet("sema-app load", flag.ContinueOnError)
	path := flags.String("workload", "", "workload JSON")
	plan := flags.Bool("plan", false, "validate explicit arrivals and write an offline plan; no credentials or network")
	specPath := flags.String("spec", "", "bind an app spec to the offline --plan output")
	out := flags.String("out", "", "report path")
	settle := flags.Duration("settle", 30*time.Second, "wait for usage rows of ended sessions")
	browser := flags.String("browser", "", "Chrome or Chromium executable for WebRTC load")
	browserListen := flags.String("browser-listen", "127.0.0.1:8783", "numeric loopback WebRTC driver origin, allowed on the gateway")
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	if *path == "" || *out == "" || *settle < 0 || flags.NArg() != 0 {
		return usageError("--workload and --out are required and --settle must be nonnegative")
	}
	if *specPath != "" && !*plan {
		return usageError("--spec requires --plan")
	}
	w, sha, err := loadtest.Load(*path)
	if err != nil {
		return err
	}
	if *plan {
		if w.Arrivals == nil {
			return usageError("--plan requires explicit arrivals")
		}
		var specSHA, nativeSHA string
		if *specPath != "" {
			raw, err := os.ReadFile(*specPath)
			if err != nil {
				return err
			}
			spec, err := appspec.Parse(raw)
			if err != nil {
				return err
			}
			transport := w.Transport
			if transport == "" {
				transport = "websocket"
			}
			if spec.Name != w.App || spec.Protocol != transport || spec.Scaling.MinWarm != w.MinWarm {
				return usageError("workload app, transport and min_warm must match the bound spec")
			}
			for _, a := range w.Arrivals {
				if a.DurationMS > int64(spec.Session.MaxDurationS)*1000 {
					return usageError("offered duration exceeds bound app session limit")
				}
			}
			nativeSHA, err = spec.Digest()
			if err != nil {
				return err
			}
			specSHA = fmt.Sprintf("%x", sha256.Sum256(raw))
		}
		data, err := json.MarshalIndent(struct {
			WorkloadSHA256   string             `json:"workload_sha256"`
			ArrivalSHA256    string             `json:"arrival_sha256"`
			Arrivals         []loadtest.Arrival `json:"arrivals"`
			SpecFileSHA256   string             `json:"spec_file_sha256,omitempty"`
			NativeSpecSHA256 string             `json:"native_spec_sha256,omitempty"`
		}{sha, w.ArrivalSHA256(), w.Arrivals, specSHA, nativeSHA}, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(*out, append(data, '\n'), 0o600)
	}
	key, api := os.Getenv("SEMA_API_KEY"), strings.TrimRight(os.Getenv("SEMA_API_URL"), "/")
	if key == "" || api == "" {
		return usageError("SEMA_API_KEY and SEMA_API_URL are required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := hostedHTTPClient() // Both API paths refuse redirects.
	defer func() { client.CloseIdleConnections() }()
	var issue loadtest.GrantIssuer
	var usageURL string
	if w.Organization != "" {
		mintKey := os.Getenv("SEMA_LOAD_SESSION_KEY")
		if mintKey == "" || mintKey == key {
			return usageError("organization load requires a separate app-bound SEMA_LOAD_SESSION_KEY")
		}
		client, key, err = organizationAPIClient(ctx, api, key, osCLICredentials{})
		if err != nil {
			return err
		}
		root := api + "/v1/orgs/" + url.PathEscape(w.Organization)
		grantURL := root + "/apps/" + url.PathEscape(w.App) + "/session-grants"
		issue = func(ctx context.Context) (string, error) {
			// A grant that was minted but never received is unused and expires, so a
			// failed request is safe to repeat.
			var grant appdir.SessionGrant
			err := retryTransient(ctx, loadRetryBase, func(ctx context.Context) error {
				return loadJSON(ctx, client, http.MethodPost, grantURL, mintKey, struct{}{}, &grant)
			})
			return grant.Token, err
		}
		usageURL = root + "/usage/report"
	} else {
		usageURL = api + "/v1/usage/sessions?app=" + url.QueryEscape(w.App)
	}

	journal, err := openLoadJournal(*out)
	if err != nil {
		return err
	}
	defer journal.close()
	w.OnResult = journal.record

	start := time.Now()
	var results []loadtest.Result
	var generator loadtest.Generator
	var generatorErr error
	if w.Transport == "webrtc" {
		results, generator, generatorErr = loadtest.ExecuteBrowser(ctx, w, issue, loadtest.BrowserOptions{Executable: *browser, Listen: *browserListen})
		if generatorErr != nil && results == nil {
			return generatorErr
		}
	} else if w.Transport == "http_stream" {
		results, generator = loadtest.ExecuteStream(ctx, w, key, issue)
	} else {
		results, generator = loadtest.Execute(ctx, w, key, issue)
	}
	end := time.Now()
	usage, usageErr := waitLoadUsage(ctx, client, w, sha, start, end, results, usageURL, key, *settle)

	var allocations []loadtest.Allocation
	var allocationErr error
	if admin := os.Getenv("SEMA_APP_ADMIN_TOKEN"); admin != "" && w.Cluster != "" {
		allocations = []loadtest.Allocation{}
		allocationErr = loadJSON(ctx, client, http.MethodGet, api+"/v1/operator/allocations?cluster="+url.QueryEscape(w.Cluster), admin, nil, &allocations)
		if allocationErr != nil {
			allocations = nil
		} else if allocations == nil {
			allocations = []loadtest.Allocation{}
		}
	}
	report := loadtest.Build(w, sha, start, end, results, usage, allocations)
	report.Generator = generator
	report.DirectWebSocket = loadtest.CompareDirectWebSocket(ctx, w, results, generator)
	report.DirectStream = loadtest.CompareDirectStream(ctx, w, results, generator)
	if usageErr != nil {
		report.Usage.Clean = false
		report.Usage.ReadFailed = true
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(data, '\n'), 0o600); err != nil {
		return err
	}
	s := report.Summary
	fmt.Printf("sessions=%d ok=%d failures=%v success_rate=%.3f queue_wait_p95_ms=%.0f first_media_p95_ms=%.0f admission_p99_ms=%.1f first_useful_p99_ms=%.1f failed_minutes=%.3f denied_minutes=%.3f generator_bound=%v usage_clean=%v\n",
		s.Total, s.OK, s.Failures, s.SuccessRate, s.QueueWaitP95MS, s.FirstMediaP95MS, s.Admission.P99, s.FirstUseful.P99,
		s.FailedMinutes, s.DeniedMinutes, generator.GeneratorBound, report.Usage.Clean)
	if report.Cost != nil {
		fmt.Printf("estimated_usd=%.4f replica_hours=%.4f usd_per_successful_session_minute=%.4f (estimate, not billing)\n",
			report.Cost.EstimatedUSD, report.Cost.ReplicaHours, report.Cost.USDPerSuccessfulSessionMinute)
	}
	if usageErr != nil {
		return fmt.Errorf("usage: %w", usageErr)
	}
	if allocationErr != nil {
		return fmt.Errorf("allocations: %w", allocationErr)
	}
	if generatorErr != nil {
		return generatorErr
	}
	if !report.Usage.Clean {
		return errors.New("usage reconciliation is not clean; see report")
	}
	return ctx.Err()
}

func waitLoadUsage(ctx context.Context, client *http.Client, w loadtest.Workload, sha string,
	start, end time.Time, results []loadtest.Result, endpoint, key string, settle time.Duration,
) ([]loadtest.UsageRow, error) {
	expected := make(map[string]struct{})
	for _, r := range results {
		if r.SessionID != "" {
			expected[r.SessionID] = struct{}{}
		}
	}
	deadline := time.Now().Add(settle)
	var last []loadtest.UsageRow
	for {
		var rows []loadtest.UsageRow
		var err error
		if w.Organization == "" {
			err = loadJSON(ctx, client, http.MethodGet, endpoint, key, nil, &rows)
		} else {
			rows, err = loadOrgUsage(ctx, client, endpoint, key, w.App, start.UTC().Truncate(time.Microsecond),
				time.Now().UTC().Truncate(time.Microsecond).Add(time.Microsecond))
		}
		if err != nil {
			// A brief API or edge outage is waited out within the settle window.
			if !transientLoadError(err) || !time.Now().Before(deadline) {
				return last, err
			}
		} else {
			last = rows
		}
		if err == nil && (loadtest.Build(w, sha, start, end, results, rows, nil).Usage.Matched >= len(expected) || !time.Now().Before(deadline)) {
			return last, nil
		}
		timer := time.NewTimer(min(time.Second, max(0, time.Until(deadline))))
		select {
		case <-ctx.Done():
			timer.Stop()
			return last, ctx.Err()
		case <-timer.C:
		}
	}
}

func loadOrgUsage(ctx context.Context, client *http.Client, endpoint, key, app string, from, to time.Time) ([]loadtest.UsageRow, error) {
	q := url.Values{"app": {app}, "from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}
	var data appdir.OrgUsageReport
	err := loadJSON(ctx, client, http.MethodGet, endpoint+"?"+q.Encode(), key, nil, &data)
	var status cliHTTPError
	if errors.As(err, &status) && status.status == http.StatusUnprocessableEntity && to.Sub(from) >= 2*time.Microsecond {
		// The existing report caps each half-open window. Subdivide it without losing
		// rows or double-counting boundary timestamps.
		mid := from.Add(to.Sub(from) / 2).Truncate(time.Microsecond)
		first, err := loadOrgUsage(ctx, client, endpoint, key, app, from, mid)
		if err != nil {
			return nil, err
		}
		second, err := loadOrgUsage(ctx, client, endpoint, key, app, mid, to)
		return append(first, second...), err
	}
	if err != nil {
		return nil, err
	}
	rows := make([]loadtest.UsageRow, 0, len(data.Sessions)+len(data.Unconnected))
	for _, s := range data.Sessions {
		rows = append(rows, loadtest.UsageRow{
			SessionID: s.SessionID, App: s.App, Reason: s.EndReason,
			SessionMinutes: s.SessionMinutes, StartedAt: s.StartedAt, EndedAt: s.EndedAt,
		})
	}
	for _, s := range data.Unconnected {
		rows = append(rows, loadtest.UsageRow{
			SessionID: s.SessionID, App: s.App, Reason: s.EndReason,
			StartedAt: s.AdmittedAt, EndedAt: s.EndedAt, Unconnected: true,
		})
	}
	return rows, nil
}

func loadJSON(ctx context.Context, client *http.Client, method, target, token string, body, out any) error {
	call, cancel := context.WithTimeout(ctx, loadRequestTimeout)
	defer cancel()
	data, err := requestCLIAPI(call, client, method, target, token, body, "", true)
	if err != nil {
		// One request outliving its own bound is unreachable, not final, while the caller's
		// deadline still has room (Plan 31 M0: grants during an RDS failover hung 15 s and the
		// sessions gave up with 165 s of their dial deadline left).
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return errAPIUnreachable
		}
		return err
	}
	var env struct {
		OK   bool            `json:"ok"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(data, &env) != nil || !env.OK || json.Unmarshal(env.Data, out) != nil {
		return errors.New("load API returned an invalid response")
	}
	return nil
}

// loadRequestTimeout bounds one load API request; retryTransient bounds the whole attempt.
var loadRequestTimeout = 15 * time.Second

// loadRetryBase is the first wait before a transient API failure is retried; it doubles to 2 s.
const loadRetryBase = 250 * time.Millisecond

// transientLoadError reports a failure that retrying can fix: no response at all, or a
// gateway-class status from the edge or API.
func transientLoadError(err error) bool {
	var status cliHTTPError
	if errors.As(err, &status) {
		return status.status == http.StatusBadGateway || status.status == http.StatusServiceUnavailable ||
			status.status == http.StatusGatewayTimeout
	}
	return errors.Is(err, errAPIUnreachable)
}

// retryTransient calls call until it succeeds, fails permanently, or ctx ends, and then
// returns the last failure.
func retryTransient(ctx context.Context, base time.Duration, call func(context.Context) error) error {
	wait := base
	for {
		err := call(ctx)
		if err == nil || !transientLoadError(err) {
			return err
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
		wait = min(2*wait, 2*time.Second)
	}
}

// loadJournal appends each finished session to <out without .json>.sessions.jsonl and syncs it,
// so a run that is killed or loses its final report keeps its per-session evidence (Plan 31
// M0: the attempt 6 soak lost its final probe report). The report stays the source of truth.
type loadJournal struct {
	file *os.File
	err  error
}

func loadJournalPath(out string) string {
	return strings.TrimSuffix(out, ".json") + ".sessions.jsonl"
}

func openLoadJournal(out string) (*loadJournal, error) {
	file, err := os.OpenFile(loadJournalPath(out), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open load journal: %w", err)
	}
	return &loadJournal{file: file}, nil
}

// record is called one result at a time. A write failure is reported once on stderr and the
// load continues: the journal is extra evidence, never a reason to stop serving sessions.
func (j *loadJournal) record(r loadtest.Result) {
	if j.err != nil {
		return
	}
	line, err := json.Marshal(r)
	if err == nil {
		_, err = j.file.Write(append(line, '\n'))
	}
	if err == nil {
		err = j.file.Sync()
	}
	if err != nil {
		j.err = err
		fmt.Fprintf(os.Stderr, "sema-app load: session journal stopped: %v\n", err)
	}
}

func (j *loadJournal) close() {
	if err := j.file.Close(); err != nil && j.err == nil {
		fmt.Fprintf(os.Stderr, "sema-app load: session journal close: %v\n", err)
	}
}
