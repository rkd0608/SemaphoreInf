package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// enableModelAPIs turns on Model APIs when SEMA_MODEL_CATALOG names the operator's catalog.
// Card top-ups need STRIPE_SECRET_KEY and STRIPE_WEBHOOK_SECRET in the process environment.
// With SEMA_MODEL_CATALOG_DB=1 the file only seeds the database catalog (ADR-152 §4.5).
func enableModelAPIs(ctx context.Context, server *appapi.Server, db catalogDB, getenv func(string) string) error {
	path := getenv("SEMA_MODEL_CATALOG")
	if path == "" {
		if getenv("SEMA_MODEL_CATALOG_DB") == "1" {
			return errors.New("SEMA_MODEL_CATALOG_DB=1 needs SEMA_MODEL_CATALOG, the seed and on-switch of Model APIs")
		}
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("SEMA_MODEL_CATALOG: %w", err)
	}
	defer file.Close()
	useDB := getenv("SEMA_MODEL_CATALOG_DB") == "1"
	catalog, err := loadModelCatalog(ctx, file, useDB, db)
	if err != nil {
		return fmt.Errorf("SEMA_MODEL_CATALOG: %w", err)
	}
	cfg := appapi.ModelAPIs{Catalog: catalog, Proxy: modelapi.Proxy{Client: engineClient()}}
	secret, webhook := getenv("STRIPE_SECRET_KEY"), getenv("STRIPE_WEBHOOK_SECRET")
	switch {
	case secret == "" && webhook == "":
	case secret == "" || webhook == "":
		return errors.New("card top-ups need both STRIPE_SECRET_KEY and STRIPE_WEBHOOK_SECRET")
	default:
		stripe, err := modelapi.NewStripe(modelapi.StripeConfig{
			SecretKey: secret, WebhookSecret: webhook, APIBase: getenv("SEMA_STRIPE_API_BASE"),
			ConsoleOrigin: getenv("SEMA_PUBLIC_ORIGIN"),
		}, nil)
		if err != nil {
			return fmt.Errorf("card top-ups (SEMA_PUBLIC_ORIGIN is the console's return address): %w", err)
		}
		cfg.Stripe = stripe
	}
	if err := server.EnableModelAPIs(cfg); err != nil {
		return err
	}
	if !useDB {
		return nil
	}
	if err := server.EnableModelCatalog(nil); err != nil {
		return err
	}
	// The user's licence approval token: without it licence approvals are unavailable.
	if token := getenv("SEMA_LICENCE_APPROVAL_TOKEN"); token != "" {
		if err := server.SetLicenceApprovalToken(token); err != nil {
			return fmt.Errorf("SEMA_LICENCE_APPROVAL_TOKEN: %w", err)
		}
	}
	// Dedicated copies of catalog revisions (Plan 39 R5b): off unless asked for.
	if getenv("SEMA_CATALOG_DEDICATED") == "1" {
		if err := server.EnableCatalogDedicated(); err != nil {
			return fmt.Errorf("SEMA_CATALOG_DEDICATED: %w", err)
		}
	}
	go runCatalogMaintenance(ctx, db)
	return nil
}

// loadModelCatalog reads the JSON file, or with the database catalog seeds it and serves
// what the database holds.
func loadModelCatalog(ctx context.Context, file io.Reader, useDB bool, db catalogDB) (*modelapi.Catalog, error) {
	if !useDB {
		return modelapi.ParseCatalog(file)
	}
	if db == nil {
		return nil, errors.New("SEMA_MODEL_CATALOG_DB needs the durable directory")
	}
	seed, err := modelapi.ParseCatalogSeed(file)
	if err != nil {
		return nil, err
	}
	return seedModelCatalog(ctx, db, seed)
}

// engineClient waits a bounded time for an engine to answer but never cuts a stream short.
func engineClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
	}}
}
