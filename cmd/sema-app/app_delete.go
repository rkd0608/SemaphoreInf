package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

const deletePollInterval = 2 * time.Second

// runOrgAppDelete requests an organization app's delete and waits, showing each phase once,
// until retirement is confirmed. A wait that ends early leaves the delete running.
func runOrgAppDelete(base, org, app, token string, wait time.Duration, jsonOutput bool, out io.Writer) error {
	if wait < 0 {
		return usageError("--wait must be zero or positive")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	setup, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	client, token, err := organizationAPIClient(setup, base, token, osCLICredentials{})
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	root := base + "/v1/orgs/" + url.PathEscape(org) + "/apps/" + url.PathEscape(app)
	// Every poll repeats the idempotent DELETE, so the waiting client also finishes the delete
	// once nothing remains, without depending on the API's background sweep.
	return waitForOrgAppDelete(ctx, func(ctx context.Context, _ bool) (appdir.OrgAppDeletion, error) {
		data, err := requestCLIAPI(ctx, client, http.MethodDelete, root, token, nil, "", true)
		if err != nil {
			return appdir.OrgAppDeletion{}, err
		}
		var reply struct {
			Data appdir.OrgAppDeletion `json:"data"`
		}
		if err := json.Unmarshal(data, &reply); err != nil || reply.Data.Phase == "" {
			return appdir.OrgAppDeletion{}, errors.New("the API returned an invalid delete status")
		}
		return reply.Data, nil
	}, wait, deletePollInterval, jsonOutput, out)
}

// waitForOrgAppDelete is the request-and-poll loop, separated for tests.
func waitForOrgAppDelete(ctx context.Context, read func(context.Context, bool) (appdir.OrgAppDeletion, error),
	wait, poll time.Duration, jsonOutput bool, out io.Writer,
) error {
	status, err := read(ctx, true)
	if err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	last := ""
	show := func(s appdir.OrgAppDeletion) {
		if jsonOutput || s.Phase == last {
			return
		}
		last = s.Phase
		switch s.Phase {
		case "draining":
			say(out, "Deleting %s: no new sessions; waiting for %d live session(s) to end", s.App, s.OpenSessions)
		case "cleanup_pending":
			say(out, "Deleting %s: sessions ended; stopping %d worker(s)", s.App, s.UnreleasedReplicas+s.OpenAllocations)
		case "deleting":
			say(out, "Deleting %s: everything stopped; finishing", s.App)
		case "deleted":
			say(out, "Deleted %s. Its workers are stopped and its usage is settled.", s.App)
		}
	}
	finish := func(s appdir.OrgAppDeletion) error {
		if jsonOutput {
			return json.NewEncoder(out).Encode(s)
		}
		return nil
	}
	show(status)
	if status.Phase == "deleted" || wait == 0 {
		if status.Phase != "deleted" && !jsonOutput {
			say(out, "The delete continues. Check it with: sema-app app delete --wait 10m")
		}
		return finish(status)
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		select {
		case <-ctx.Done():
			if !jsonOutput {
				say(out, "Stopped waiting. The delete continues; run sema-app app delete again to follow it.")
			}
			return finish(status)
		case <-deadline.C:
			return fmt.Errorf("%s is not deleted after %s (phase %s); the delete continues, so run sema-app app delete again to follow it", status.App, wait, status.Phase)
		case <-time.After(poll):
		}
		next, err := read(ctx, false)
		if ctx.Err() != nil {
			continue
		}
		if err != nil {
			say(out, "  (status read failed, retrying: %v)", err)
			continue
		}
		status = next
		show(status)
		if status.Phase == "deleted" {
			return finish(status)
		}
	}
}
