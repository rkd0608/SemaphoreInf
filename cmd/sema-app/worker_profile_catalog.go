package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/provider/digitaloceanprov"
	"github.com/semaphoreinf/platform/pkg/provider/ec2prov"
	"github.com/semaphoreinf/platform/pkg/provider/registry"
	"github.com/semaphoreinf/platform/pkg/provider/scalewayprov"
)

func workerProfileCatalog(path string, getenv func(string) string, adapters map[string]controllerProviderAdapter) (appapi.WorkerIdentityVerifier, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > 1<<20 {
		return nil, errors.New("worker provider catalog exceeds 1 MiB")
	}
	profiles, err := parseProviderPlacements(io.LimitReader(file, (1<<20)+1), nil, "", adapters, true)
	if err != nil {
		return nil, err
	}
	// Complete offline validation and observer support checks precede every credential load.
	for _, p := range profiles {
		if adapters[p.provider].ConfigureVerifier == nil {
			return nil, errors.New("worker catalog contains a provider without exact-profile identity observation")
		}
	}
	verifiers := map[string]appapi.WorkerIdentityVerifier{}
	for _, p := range profiles {
		id, verifier, err := adapters[p.provider].ConfigureVerifier(p.config, getenv)
		if err != nil {
			return nil, err
		}
		if _, exists := verifiers[id]; exists {
			return nil, errors.New("worker catalog has duplicate launch identities")
		}
		verifiers[id] = verifier
	}
	return appapi.NewWorkerProfileRegistry(verifiers)
}
func configureEC2Verifier(raw json.RawMessage, _ func(string) string) (string, registry.WorkerVerifier, error) {
	var p ec2prov.LaunchProfile
	if err := decodeProviderConfig(bytes.NewReader(raw), &p); err != nil {
		return "", nil, err
	}
	if err := p.Validate(); err != nil {
		return "", nil, err
	}
	credentials, _, err := awsCredentials("SEMA_WORKER_EC2")
	if err != nil {
		return "", nil, err
	}
	v, err := ec2prov.NewIdentityVerifier(p.Profile, credentials, p.IngressPort, p.ICEUDPPort)
	if err != nil {
		return "", nil, err
	}
	id, _ := v.LaunchProfile()
	return id, v, nil
}
func configureScalewayVerifier(raw json.RawMessage, getenv func(string) string) (string, registry.WorkerVerifier, error) {
	var p scalewayprov.Profile
	if err := decodeProviderConfig(bytes.NewReader(raw), &p); err != nil {
		return "", nil, err
	}
	v, err := newScaleway(p, getenv)
	if err != nil {
		return "", nil, err
	}
	id, _ := v.LaunchProfile()
	return id, v, nil
}
func configureDigitalOceanVerifier(raw json.RawMessage, getenv func(string) string) (string, registry.WorkerVerifier, error) {
	var p digitaloceanprov.Profile
	if err := decodeProviderConfig(bytes.NewReader(raw), &p); err != nil {
		return "", nil, err
	}
	v, err := newDigitalOcean(p, getenv)
	if err != nil {
		return "", nil, err
	}
	id, _ := v.LaunchProfile()
	return id, v, nil
}
