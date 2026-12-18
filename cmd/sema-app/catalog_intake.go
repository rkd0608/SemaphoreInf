package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/semaphoreinf/platform/pkg/modelintake"
)

// runCatalogIntake is the open-model intake (Plan 39 R6). It is off by default: nothing runs
// it unless an operator does, once or with --watch. It reads public Hub and GitHub metadata
// only (never weights) and writes release records, intake readings and licence proposals
// through the catalog operator API with the admin token from the process environment.
func runCatalogIntake(args []string, out io.Writer) error {
	const usage = "usage: sema-app catalog-intake run [--repo OWNER/NAME]... [--filter pipeline:TAG|author:ORG]... [--default-filters] " +
		"[--min-likes N] [--first-run DUR] [--max-repos N] [--draft-dir DIR --adapter-commit SHA] [--watch DUR] [--json]\n" +
		"       sema-app catalog-intake proposals [--release REL_ID]\n" +
		"       sema-app catalog-intake decide --proposal RECORD_ID (--confirm | --reject) --reviewer NAME --reason TEXT"
	if len(args) == 0 {
		return usageError(usage)
	}
	switch args[0] {
	case "run":
		return runIntakeWatcher(args[1:], out, usage)
	case "proposals":
		return runIntakeProposals(args[1:], out, usage)
	case "decide":
		return runIntakeDecide(args[1:], out, usage)
	}
	return usageError(usage)
}

func intakeOperatorAPI() (*modelintake.OperatorAPI, error) {
	base, token := apiBase(), os.Getenv("SEMA_APP_ADMIN_TOKEN")
	if base == "" || token == "" {
		return nil, usageError("SEMA_API_URL and SEMA_APP_ADMIN_TOKEN are required in the process environment")
	}
	return modelintake.NewOperatorAPI(base, token, &http.Client{Timeout: 30 * time.Second})
}

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func runIntakeWatcher(args []string, out io.Writer, usage string) error {
	flags := flag.NewFlagSet("sema-app catalog-intake run", flag.ContinueOnError)
	var repos, filters listFlag
	flags.Var(&repos, "repo", "a Hub repo to process (repeatable)")
	flags.Var(&filters, "filter", "pipeline:TAG or author:ORG to watch (repeatable)")
	defaults := flags.Bool("default-filters", false, "watch any-to-any, audio-to-audio and text-to-speech")
	minLikes := flags.Int64("min-likes", 20, "pipeline filters: skip repos with fewer likes (followed orgs and --repo exempt)")
	firstRun := flags.Duration("first-run", 14*24*time.Hour, "how far back a filter with no cursor looks")
	maxRepos := flags.Int("max-repos", 100, "repos per filter per run; the cursor resumes after the last one done")
	draftDir := flags.String("draft-dir", "", "write a draft wrapper per release under this directory")
	adapter := flags.String("adapter-commit", "", "semafore-engines commit whose engines/realtime drafts install (with --draft-dir)")
	watch := flags.Duration("watch", 0, "repeat every DUR until interrupted (0: run once)")
	asJSON := flags.Bool("json", false, "print results as JSON")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usageError(usage)
	}
	cfg := modelintake.Config{Repos: repos, MinLikes: *minLikes, FirstRun: *firstRun, MaxRepos: *maxRepos}
	for _, r := range repos {
		if !modelintake.ValidRepoID(r) {
			return usageError(fmt.Sprintf("--repo %q: want owner/name", r))
		}
	}
	for _, f := range filters {
		pf, err := modelintake.ParseFilter(f)
		if err != nil {
			return usageError(err.Error())
		}
		cfg.Filters = append(cfg.Filters, pf)
	}
	if *defaults {
		cfg.Filters = append(cfg.Filters, modelintake.DefaultFilters()...)
	}
	if len(cfg.Repos) == 0 && len(cfg.Filters) == 0 {
		return usageError("nothing to watch: give --repo, --filter or --default-filters")
	}
	if *watch != 0 && *watch < 5*time.Minute {
		return usageError("--watch must be at least 5m (the Hub's anonymous rate limit)")
	}
	w := &modelintake.Watcher{Config: cfg}
	if *draftDir != "" {
		if len(*adapter) != 40 {
			return usageError("--draft-dir needs --adapter-commit, the full semafore-engines commit")
		}
		w.Drafter = &modelintake.FileDrafter{Dir: *draftDir, AdapterCommit: *adapter}
	}
	store, err := intakeOperatorAPI()
	if err != nil {
		return err
	}
	w.Store = store
	w.Families = store // the catalog's licence families (0115), with our marker templates
	client := &http.Client{Timeout: 60 * time.Second}
	w.Clients = modelintake.Clients{
		HF: modelintake.NewHF("", client, nil), GitHub: modelintake.NewGitHub("", client, nil, os.Getenv("GITHUB_TOKEN")),
		Pages: modelintake.NewPages(nil, nil), // card-supplied URLs: public https addresses only
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	for {
		res, err := w.RunOnce(ctx)
		if perr := printIntakeResults(out, res, *asJSON); perr != nil {
			return perr
		}
		if *watch == 0 {
			if err != nil {
				return err
			}
			return failedIntake(res)
		}
		if err != nil && ctx.Err() == nil {
			// Watching: a store or Hub outage is retried at the next tick.
			fmt.Fprintf(os.Stderr, "catalog-intake: %v (retrying in %s)\n", err, *watch)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(*watch):
		}
	}
}

// failedIntake makes a run with failed repos exit non-zero.
func failedIntake(res []modelintake.Result) error {
	n := 0
	for _, r := range res {
		if r.Action == "failed" {
			n++
		}
	}
	if n > 0 {
		return fmt.Errorf("catalog-intake: %d repo(s) failed", n)
	}
	return nil
}

func printIntakeResults(out io.Writer, res []modelintake.Result, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	tw := tabwriter.NewWriter(out, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tACTION\tRELEASE\tRECORD CLASS\tPROPOSED\tFAMILY\tPROPOSAL\tNOTE")
	for _, r := range res {
		proposed, family, note := "", "", r.Reason
		if r.Proposal != nil {
			proposed, family = r.Proposal.Class, strings.Join(r.Proposal.Families, ",")
			if note == "" && len(r.Proposal.Conflicts) > 0 {
				note = r.Proposal.Conflicts[0]
			}
		}
		if r.Draft != "" {
			note = strings.TrimSpace(note + " draft " + r.Draft)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Repo, r.Action, r.ReleaseID, r.Class, proposed, family, r.Recorded, note)
	}
	return tw.Flush()
}

func runIntakeProposals(args []string, out io.Writer, usage string) error {
	flags := flag.NewFlagSet("sema-app catalog-intake proposals", flag.ContinueOnError)
	release := flags.String("release", "", "list one release's licence records (default: every open proposal)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usageError(usage)
	}
	if *release != "" {
		return intakeCall(out, http.MethodGet, "/v1/operator/catalog/releases/"+url.PathEscape(*release)+"/licence-records", nil, "")
	}
	return intakeCall(out, http.MethodGet, "/v1/operator/catalog/licence-proposals", nil, "")
}

// runIntakeDecide confirms or rejects a proposed licence record (R4's routes, 0115). It is the
// operator's step: the watcher never decides. A decision that loosens a class also needs the
// user-held SEMA_LICENCE_APPROVAL_TOKEN in the process environment; to decide a different
// class than proposed, record it with the operator's licence-records route instead.
func runIntakeDecide(args []string, out io.Writer, usage string) error {
	flags := flag.NewFlagSet("sema-app catalog-intake decide", flag.ContinueOnError)
	proposal := flags.String("proposal", "", "the proposed licence record's id")
	confirm := flags.Bool("confirm", false, "confirm the proposed record")
	reject := flags.Bool("reject", false, "reject the proposed record")
	reviewer := flags.String("reviewer", "", "who decided, kept in the record and the audit trail")
	reason := flags.String("reason", "", "why, kept in the record and the audit trail")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *proposal == "" || *confirm == *reject || flags.NArg() != 0 || strings.TrimSpace(*reviewer) == "" || strings.TrimSpace(*reason) == "" {
		return usageError(usage)
	}
	if _, err := strconv.ParseInt(*proposal, 10, 64); err != nil {
		return usageError("--proposal is the licence record id (a number)")
	}
	action := "reject"
	if *confirm {
		action = "confirm"
	}
	return intakeCall(out, http.MethodPost, "/v1/operator/catalog/licence-proposals/"+*proposal+"/"+action,
		map[string]any{"decided_by": *reviewer, "note": *reason}, os.Getenv("SEMA_LICENCE_APPROVAL_TOKEN"))
}

func intakeCall(out io.Writer, method, path string, body any, approval string) error {
	api, err := intakeOperatorAPI() // https, or plain http only to loopback
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	data, err := api.Call(ctx, method, path, body, approval)
	if err != nil {
		return err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, data, "", "  "); err != nil {
		return fmt.Errorf("catalog-intake: response: %w", err)
	}
	pretty.WriteByte('\n')
	_, err = out.Write(pretty.Bytes())
	return err
}
