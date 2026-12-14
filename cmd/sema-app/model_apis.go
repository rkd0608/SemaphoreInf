package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// enableModelAPIs turns on Model APIs when SEMA_MODEL_CATALOG names the operator's catalog.
// Card top-ups need STRIPE_SECRET_KEY and STRIPE_WEBHOOK_SECRET in the process environment.
func enableModelAPIs(server *appapi.Server, getenv func(string) string) error {
	path := getenv("SEMA_MODEL_CATALOG")
	if path == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("SEMA_MODEL_CATALOG: %w", err)
	}
	defer file.Close()
	catalog, err := modelapi.ParseCatalog(file)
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
	return server.EnableModelAPIs(cfg)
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
