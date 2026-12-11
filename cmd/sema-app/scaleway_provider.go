package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/registry"
	"github.com/semaphoreinf/platform/pkg/provider/scalewayprov"
)

func scalewayProvider(raw json.RawMessage) (providerFactory, error) {
	var profile scalewayprov.Profile
	if err := decodeProviderConfig(bytes.NewReader(raw), &profile); err != nil {
		return nil, err
	}
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	return func() (appdir.Provider, error) { return newScaleway(profile, os.Getenv) }, nil
}

func scalewayVerifier(getenv func(string) string) (registry.WorkerVerifier, error) {
	raw, err := os.ReadFile(getenv("SEMA_WORKER_SCALEWAY_PROFILE_FILE"))
	if err != nil {
		return nil, err
	}
	var profile scalewayprov.Profile
	if err := decodeProviderConfig(bytes.NewReader(raw), &profile); err != nil {
		return nil, err
	}
	return newScaleway(profile, getenv)
}
func newScaleway(profile scalewayprov.Profile, getenv func(string) string) (*scalewayprov.Launcher, error) {
	key, err := hex.DecodeString(getenv("SEMA_SCALEWAY_LAUNCH_KEY"))
	if err != nil || len(key) != 32 {
		return nil, errors.New("SEMA_SCALEWAY_LAUNCH_KEY must be 64 hex digits")
	}
	return scalewayprov.New(profile, func(context.Context) (string, error) {
		token := getenv("SEMA_SCALEWAY_SECRET_KEY")
		if token == "" {
			return "", errors.New("Scaleway credentials unavailable")
		}
		return token, nil
	}, key, nil)
}
