package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// runStartupCachePurge is the operator's removal of registered startup caches (ADR-153): one
// key of an organization, or with --all every cache it has. Later starts of those keys miss
// and capture afresh. It removes registry rows only; archives stay in the organization's object
// store. The database credential comes from the process environment, never a flag.
func runStartupCachePurge(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("startup-cache-purge", flag.ContinueOnError)
	org := flags.String("org", "", "organization ID (org_<64 hex>) whose caches to remove")
	key := flags.String("key", "", "the one cache key (64 hex) to remove")
	all := flags.Bool("all", false, "remove every startup cache of the organization (instead of --key)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	switch {
	case flags.NArg() != 0:
		return errors.New("startup-cache-purge takes no positional arguments")
	case *org == "":
		return errors.New("startup-cache-purge needs --org")
	case (*key == "") == !*all:
		return errors.New("startup-cache-purge needs exactly one of --key or --all")
	}
	dsn := os.Getenv("SEMA_APP_DSN")
	if dsn == "" {
		return errors.New("SEMA_APP_DSN is required in the process environment")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := appdir.Open(ctx, dsn)
	if err != nil {
		return errors.New("cannot open the service database")
	}
	defer store.Close()
	n, err := store.PurgeStartupCaches(ctx, *org, *key)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "removed %d startup cache registration(s) of %s\n", n, *org)
	return err
}
