package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/loadtest"
)

// runLoad executes an immutable workload and writes a report (ADR-062). Credentials come from
// the environment: SEMA_API_KEY (sessions and usage), SEMA_API_URL, and optionally
// SEMA_APP_ADMIN_TOKEN for the operator allocation ledger (cost).
func runLoad(args []string) error {
	flags := flag.NewFlagSet("sema-app load", flag.ContinueOnError)
	path := flags.String("workload", "", "workload JSON")
	out := flags.String("out", "", "report path")
	settle := flags.Duration("settle", 30*time.Second, "wait for usage rows of ended sessions")
	if err := flags.Parse(args); err != nil {
		return err
	}
	key, api := os.Getenv("SEMA_API_KEY"), strings.TrimRight(os.Getenv("SEMA_API_URL"), "/")
	if *path == "" || *out == "" || key == "" || api == "" {
		return errors.New("--workload, --out, SEMA_API_KEY and SEMA_API_URL are required")
	}
	w, sha, err := loadtest.Load(*path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	start := time.Now()
	results := loadtest.Run(ctx, w, key)
	end := time.Now()
	connected := 0
	for _, r := range results {
		if r.SessionID != "" {
			connected++
		}
	}
	var usage []loadtest.UsageRow
	deadline := time.Now().Add(*settle)
	for {
		usage = nil
		if err := getJSON(ctx, api+"/v1/usage/sessions?app="+url.QueryEscape(w.App), key, &usage); err != nil {
			return fmt.Errorf("usage: %w", err)
		}
		if loadtest.Build(w, sha, start, end, results, usage, nil).Usage.Matched >= connected || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	var allocations []loadtest.Allocation
	if admin := os.Getenv("SEMA_APP_ADMIN_TOKEN"); admin != "" && w.Cluster != "" {
		if err := getJSON(ctx, api+"/v1/operator/allocations?cluster="+url.QueryEscape(w.Cluster), admin, &allocations); err != nil {
			return fmt.Errorf("allocations: %w", err)
		}
		if allocations == nil {
			allocations = []loadtest.Allocation{}
		}
	}
	report := loadtest.Build(w, sha, start, end, results, usage, allocations)
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
		return err
	}
	s := report.Summary
	fmt.Printf("sessions=%d ok=%d failures=%v success_rate=%.3f queue_wait_p95_ms=%.0f first_media_p95_ms=%.0f usage_clean=%v\n",
		s.Total, s.OK, s.Failures, s.SuccessRate, s.QueueWaitP95MS, s.FirstMediaP95MS, report.Usage.Clean)
	if report.Cost != nil {
		fmt.Printf("estimated_usd=%.4f replica_hours=%.4f usd_per_successful_session_minute=%.4f (estimate, not billing)\n",
			report.Cost.EstimatedUSD, report.Cost.ReplicaHours, report.Cost.USDPerSuccessfulSessionMinute)
	}
	if !report.Usage.Clean {
		return errors.New("usage reconciliation is not clean; see report")
	}
	return nil
}

func getJSON(ctx context.Context, target, token string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	var env struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil || !env.OK {
		return fmt.Errorf("%s: %s %s", target, resp.Status, env.Error)
	}
	return json.Unmarshal(env.Data, out)
}
