package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/pgpool"
)

// Read only numeric settings and extension readiness, never credentials or query text.
func runDatabaseSettings(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("db-settings", flag.ContinueOnError)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("db-settings takes no positional arguments")
	}
	dsn := os.Getenv("SEMA_APP_DSN")
	if dsn == "" {
		return errors.New("SEMA_APP_DSN is required in the process environment")
	}
	pool, err := pgpool.Config(dsn)
	if err != nil {
		return errors.New("invalid service database connection configuration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, pool.ConnConfig)
	if err != nil {
		return errors.New("cannot open fresh service database connection")
	}
	defer conn.Close(ctx)
	var result struct {
		Database        string   `json:"database"`
		Role            string   `json:"role"`
		MaxConnections  int      `json:"max_connections"`
		Reserved        int      `json:"reserved_connections"`
		Main            int32    `json:"main_pool_max_conns"`
		Renewal         int      `json:"renewal_pool_max_conns"`
		Libraries       []string `json:"shared_preload_libraries"`
		TrackActivities bool     `json:"track_activities"`
		TrackIO         bool     `json:"track_io_timing"`
		Statements      bool     `json:"statements_usable"`
		Pending         []string `json:"pending_restart"`
	}
	var libraries string
	err = conn.QueryRow(ctx, `SELECT current_database(), current_user,
	 current_setting('max_connections')::int,
	 current_setting('superuser_reserved_connections')::int + current_setting('reserved_connections')::int,
	 current_setting('shared_preload_libraries'), current_setting('track_activities')::bool,
	 current_setting('track_io_timing')::bool,
	 ARRAY(SELECT name FROM pg_settings WHERE pending_restart ORDER BY name)
	`).Scan(&result.Database, &result.Role, &result.MaxConnections, &result.Reserved,
		&libraries, &result.TrackActivities, &result.TrackIO, &result.Pending)
	if err != nil {
		return errors.New("cannot read effective database settings")
	}
	if _, err := conn.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS pg_stat_statements"); err != nil {
		return errors.New("cannot prepare database statement diagnostics")
	}
	var count int64
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_stat_statements").Scan(&count); err != nil {
		return errors.New("database statement diagnostics are unavailable")
	}
	result.Main, result.Renewal, result.Statements = pool.MaxConns, appdir.RenewalPoolMaxConns, true
	result.Libraries = []string{}
	for _, name := range strings.Split(libraries, ",") {
		if name = strings.Trim(strings.TrimSpace(name), `"`); name != "" {
			result.Libraries = append(result.Libraries, name)
		}
	}
	return json.NewEncoder(out).Encode(result)
}
