package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Use a fresh direct connection so pgpool's startup default cannot mask a missing role setting.
func runDatabaseIdleDefault(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("db-idle-default", flag.ContinueOnError)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("db-idle-default takes no positional arguments")
	}
	dsn := os.Getenv("SEMA_APP_DSN")
	if dsn == "" {
		return errors.New("SEMA_APP_DSN is required in the process environment")
	}
	pool, err := pgxpool.ParseConfig(dsn)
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
	var role, source string
	var milliseconds int
	err = conn.QueryRow(ctx, `
		SELECT current_user, setting::int, source
		FROM pg_settings
		WHERE name = 'idle_in_transaction_session_timeout' AND unit = 'ms'
	`).Scan(&role, &milliseconds, &source)
	if err != nil {
		return errors.New("cannot read service role idle transaction setting")
	}
	return json.NewEncoder(out).Encode(struct {
		Role         string `json:"role"`
		Milliseconds int    `json:"milliseconds"`
		Source       string `json:"source"`
	}{role, milliseconds, source})
}
