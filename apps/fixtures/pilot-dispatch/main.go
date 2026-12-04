package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: pilot-dispatch serve|replay|trace")
	}
	mode, args := args[0], args[1:]
	flags := flag.NewFlagSet(mode, flag.ContinueOnError)
	catalogPath := flags.String("catalog", "/catalog.json", "dispatch tone catalog")
	revision := flags.String("revision", "v1", "served or expected app revision label")
	switch mode {
	case "trace":
		slots := flags.Int("slots", 1, "equal offered sessions and fixed warm slots per wave")
		waves := flags.Int("waves", 12, "open-loop waves five seconds apart")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if *slots < 1 || *slots > 64 || *waves < 1 || *waves > 256 / *slots {
			return errors.New("trace requires 1–64 slots and 1–256 total offers")
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(fixedCohort(*slots, *waves))
	case "serve":
		listen := flags.String("listen", ":8765", "listen address")
		warmup := flags.Duration("warmup", 0, "bounded startup delay for fault and readiness tests")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if *warmup < 0 || *warmup > 30*time.Second || *revision == "" || len(*revision) > 32 {
			return errors.New("invalid warmup or app revision label")
		}
		tones, err := readCatalog(*catalogPath)
		if err != nil {
			return err
		}
		if !wait(ctx, *warmup) {
			return ctx.Err()
		}
		var generation [16]byte
		if _, err := rand.Read(generation[:]); err != nil {
			return err
		}
		server := &http.Server{
			Addr: *listen, Handler: dispatchHandler(tones, *revision, hex.EncodeToString(generation[:])),
			ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 10 * time.Second,
		}
		remove := context.AfterFunc(ctx, func() { _ = server.Close() })
		defer remove()
		err = server.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case "replay":
		tracePath := flags.String("trace", "overflow.json", "frozen arrival trace")
		endpoint := flags.String("url", "", "direct or gateway WebSocket endpoint")
		peers := flags.String("direct-peers", "", "additional comma-separated direct WebSocket endpoints")
		api := flags.String("api", "", "platform API origin for a managed replay")
		org := flags.String("org", "", "organization for a managed replay")
		app := flags.String("app", "", "platform app for a managed replay")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if _, err := safeURL(*endpoint, "wss", "ws"); err != nil {
			return err
		}
		tones, err := readCatalog(*catalogPath)
		if err != nil {
			return err
		}
		t, digest, err := readTrace(*tracePath)
		if err != nil {
			return err
		}
		arm, dials := "direct", []dialCall{directDial(*endpoint)}
		if *api != "" || *org != "" || *app != "" {
			u, err := safeURL(*api, "https", "http")
			key := os.Getenv("SEMA_LOAD_SESSION_KEY")
			if err != nil || (u.Path != "" && u.Path != "/") || *org == "" || *app == "" || key == "" || *peers != "" {
				return errors.New("managed replay requires an API origin, organization, app and SEMA_LOAD_SESSION_KEY")
			}
			arm, dials = "managed", []dialCall{managedDial(*endpoint, *api, *org, *app, key)}
		} else if *peers != "" {
			seen := map[string]bool{*endpoint: true}
			for _, peer := range strings.Split(*peers, ",") {
				if _, err := safeURL(peer, "wss", "ws"); err != nil || seen[peer] {
					return errors.New("direct peer endpoints must be valid and distinct")
				}
				seen[peer] = true
				dials = append(dials, directDial(peer))
			}
		}
		result := replay(ctx, tones, t, digest, arm, *revision, dials...)
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			return err
		}
		if !result.Pass {
			return errors.New("replay failed its declared outcomes or arrival bounds")
		}
		return nil
	default:
		return errors.New("usage: pilot-dispatch serve|replay|trace")
	}
}
