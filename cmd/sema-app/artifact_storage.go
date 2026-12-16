package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Operator-only direct database maintenance, like migrate. No customer API can
// mark its inventory ready or raise its own allowance.
func runArtifactStorage(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: artifact-storage reconcile|status|limit --org ID")
	}
	command := args[0]
	if command != "reconcile" && command != "status" && command != "limit" {
		return errors.New("unknown artifact-storage operation")
	}
	flags := flag.NewFlagSet("artifact-storage "+command, flag.ContinueOnError)
	org := flags.String("org", "", "organization ID")
	catalog := flags.String("catalog", os.Getenv("SEMA_ARTIFACT_PLACEMENT_CATALOG"), "complete placement artifact catalog (reconcile)")
	fenced := flags.Bool("confirm-writers-fenced", false, "confirm all pre-quota writers and grants revoked/drained, all historical stores included, and tombstones protected from lifecycle deletion")
	limit := flags.Int64("bytes", 0, "storage allowance; zero restores default (limit)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected artifact-storage arguments")
	}
	if _, err := appartifact.BundleOrganization("release-artifacts/" + *org + "/probe"); err != nil {
		return err
	}
	if command == "reconcile" && !*fenced {
		return errors.New("reconciliation requires --confirm-writers-fenced after offline writer/grant drain and complete store review")
	}
	if command == "limit" && (*limit < 0 || *limit > appdir.MaxArtifactStorageBytes) {
		return errors.New("invalid storage allowance")
	}
	dsn := os.Getenv("SEMA_APP_DSN")
	if dsn == "" {
		return errors.New("SEMA_APP_DSN is required in the process environment")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	store, err := appdir.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer store.Close()
	switch command {
	case "limit":
		if err = store.SetArtifactStorageLimit(ctx, *org, *limit); err != nil {
			return err
		}
	case "reconcile":
		source, err := platformArtifactStore()
		if err != nil {
			return err
		}
		objects := map[string]*appartifact.ObjectStore{"platform": source}
		if *catalog != "" {
			placements, err := apiPlacementArtifactStores(*catalog)
			if err != nil {
				return err
			}
			for name, obj := range placements {
				objects["placement/"+name] = obj
			}
		}
		inventories := map[string]func() (map[string]int64, error){}
		for _, obj := range objects {
			if err = obj.UseQuota(store); err != nil {
				return err
			}
			if err = obj.VerifyQuotaStorage(ctx); err != nil {
				return err
			}
			inventories[obj.StorageScope()] = func() (map[string]int64, error) { return obj.InventoryPayloads(ctx, *org) }
		}
		if err = store.ReconcileArtifactStorage(ctx, *org, inventories, *fenced); err != nil {
			return err
		}
	}
	usage, err := store.ArtifactStorageUsage(ctx, *org)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(usage)
}
