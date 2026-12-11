package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/digitaloceanprov"
	"github.com/semaphoreinf/platform/pkg/provider/registry"
)

func digitalOceanProvider(raw json.RawMessage) (providerFactory, error) {
	var profile digitaloceanprov.Profile
	if err := decodeProviderConfig(bytes.NewReader(raw), &profile); err != nil {
		return nil, err
	}
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	return func() (appdir.Provider, error) { return newDigitalOcean(profile, os.Getenv) }, nil
}
func newDigitalOcean(profile digitaloceanprov.Profile, getenv func(string) string) (*digitaloceanprov.Launcher, error) {
	key, err := hex.DecodeString(getenv("SEMA_DIGITALOCEAN_LAUNCH_KEY"))
	if err != nil || len(key) != 32 {
		return nil, errors.New("SEMA_DIGITALOCEAN_LAUNCH_KEY must be 64 hex digits")
	}
	return digitaloceanprov.New(profile, func(context.Context) (string, error) {
		token := getenv("SEMA_DIGITALOCEAN_TOKEN")
		if token == "" {
			return "", errors.New("DigitalOcean credentials unavailable")
		}
		return token, nil
	}, key, nil)
}
func digitalOceanVerifier(getenv func(string) string) (registry.WorkerVerifier, error) {
	raw, err := os.ReadFile(getenv("SEMA_WORKER_DIGITALOCEAN_PROFILE_FILE"))
	if err != nil {
		return nil, err
	}
	var profile digitaloceanprov.Profile
	if err := decodeProviderConfig(bytes.NewReader(raw), &profile); err != nil {
		return nil, err
	}
	return newDigitalOcean(profile, getenv)
}
