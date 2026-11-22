package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// localPlacementName keeps a simulated cloud's name visibly local, so a local placement can
// never be mistaken for a real provider in a revision's placement list.
var localPlacementName = regexp.MustCompile(`^local-[a-z0-9]{1,24}$`)

// localPlacementConfig is a catalog entry for local workers standing in for one cloud in a
// local multi-placement fleet (R6 rehearsal).
type localPlacementConfig struct {
	// ProviderName is the platform name the placement reports, "local-<name>".
	ProviderName string `json:"provider_name"`
	// RefuseFile, when this absolute path exists, makes every create a definite capacity
	// refusal, as a cloud with no capacity gives.
	RefuseFile string `json:"refuse_file,omitempty"`
	// Faults are SEMA_LOCAL_WORKER_FAULTS for this placement only.
	Faults string `json:"faults,omitempty"`
}

// configureLocalPlacement reads a local catalog entry. Each placement gets its own worker
// directory under workDir, so two placements never adopt each other's workers.
func configureLocalPlacement(raw json.RawMessage, workDir string) (providerFactory, error) {
	var cfg localPlacementConfig
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("local placement config: %w", err)
	}
	if !localPlacementName.MatchString(cfg.ProviderName) {
		return nil, errors.New("local placement provider_name must be local-<lowercase letters or digits>")
	}
	if cfg.RefuseFile != "" && !filepath.IsAbs(cfg.RefuseFile) {
		return nil, errors.New("local placement refuse_file must be an absolute path")
	}
	faults, err := parseLocalWorkerFaults(cfg.Faults)
	if err != nil {
		return nil, err
	}
	if workDir == "" {
		return nil, errors.New("local placements require --work-dir")
	}
	return func() (appdir.Provider, error) {
		binary, err := os.Executable()
		if err != nil {
			return nil, err
		}
		return newLocalWorkerProvider(localWorkerConfig{
			Binary: binary, APIURL: os.Getenv("SEMA_API_URL"),
			WorkDir: filepath.Join(workDir, cfg.ProviderName),
			Faults:  faults, Name: cfg.ProviderName, RefuseFile: cfg.RefuseFile,
		})
	}, nil
}
