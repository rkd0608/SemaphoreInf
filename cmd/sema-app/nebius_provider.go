package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/nebiusprov"
	"github.com/semaphoreinf/platform/pkg/provider/registry"
)

// Nebius placements (ADR-104). A Nebius profile is an entry in the operator's provider catalog,
// never a customer choice. Credentials come only from the process environment:
//   SEMA_NEBIUS_SERVICE_ACCOUNT_FILE  path to the service account key JSON
//   SEMA_NEBIUS_LAUNCH_KEY            64 hex digits, shared by the controller and the API

const nebiusSDKInit = 30 * time.Second

func nebiusLaunchKey(getenv func(string) string) ([]byte, error) {
	key, err := hex.DecodeString(getenv("SEMA_NEBIUS_LAUNCH_KEY"))
	if err != nil || len(key) != 32 {
		return nil, errors.New("SEMA_NEBIUS_LAUNCH_KEY must be 64 hex digits")
	}
	return key, nil
}

func decodeNebiusProfile(raw []byte) (nebiusprov.Profile, error) {
	var profile nebiusprov.Profile
	if err := decodeProviderConfig(bytes.NewReader(raw), &profile); err != nil {
		return profile, err
	}
	return profile, profile.Validate()
}

// configureNebiusProvider validates a catalog entry offline; the factory connects.
func configureNebiusProvider(raw json.RawMessage) (providerFactory, error) {
	profile, err := decodeNebiusProfile(raw)
	if err != nil {
		return nil, err
	}
	return func() (appdir.Provider, error) {
		key, err := nebiusLaunchKey(os.Getenv)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), nebiusSDKInit)
		defer cancel()
		sdk, err := nebiusprov.NewSDK(ctx, os.Getenv("SEMA_NEBIUS_SERVICE_ACCOUNT_FILE"))
		if err != nil {
			return nil, err
		}
		svc := sdk.Services().Compute().V1()
		launcher, err := nebiusprov.NewLauncher(profile, svc.Instance(), svc.Disk(), key)
		if err != nil {
			return nil, err
		}
		return launcher.WithSupply(svc.Image(), sdk.Services().Capacity().V1().ResourceAdvice(), sdk.Services().Quotas().V1().QuotaAllowance(), sdk.Services().IAM().V2().Project()), nil
	}, nil
}

// nebiusWorkerVerifier is the API's verifier for Nebius workers, from the same profile file the
// catalog entry carries (SEMA_WORKER_NEBIUS_PROFILE_FILE), the launch key and read access.
func nebiusWorkerVerifier(getenv func(string) string) (appapi.WorkerIdentityVerifier, error) {
	raw, err := os.ReadFile(getenv("SEMA_WORKER_NEBIUS_PROFILE_FILE"))
	if err != nil {
		return nil, fmt.Errorf("SEMA_WORKER_NEBIUS_PROFILE_FILE: %w", err)
	}
	profile, err := decodeNebiusProfile(raw)
	if err != nil {
		return nil, fmt.Errorf("nebius worker profile: %w", err)
	}
	key, err := nebiusLaunchKey(getenv)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), nebiusSDKInit)
	defer cancel()
	sdk, err := nebiusprov.NewSDK(ctx, getenv("SEMA_NEBIUS_SERVICE_ACCOUNT_FILE"))
	if err != nil {
		return nil, err
	}
	return nebiusprov.NewIdentityVerifier(profile, sdk.Services().Compute().V1().Instance(), key)
}

func configureNebiusVerifier(raw json.RawMessage, getenv func(string) string) (string, registry.WorkerVerifier, error) {
	profile, err := decodeNebiusProfile(raw)
	if err != nil {
		return "", nil, err
	}
	key, err := nebiusLaunchKey(getenv)
	if err != nil {
		return "", nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), nebiusSDKInit)
	defer cancel()
	sdk, err := nebiusprov.NewSDK(ctx, getenv("SEMA_NEBIUS_SERVICE_ACCOUNT_FILE"))
	if err != nil {
		return "", nil, err
	}
	verifier, err := nebiusprov.NewIdentityVerifier(profile, sdk.Services().Compute().V1().Instance(), key)
	if err != nil {
		return "", nil, err
	}
	id, _ := verifier.LaunchProfile()
	return id, verifier, nil
}
