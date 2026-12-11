package main

import (
	"encoding/json"
	"errors"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/registry"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerCatalogValidatesEveryProfileBeforeLoadingCredentials(t *testing.T) {
	loaded := 0
	adapters := map[string]controllerProviderAdapter{"test": {Version: registry.Version, Configure: func(raw json.RawMessage) (providerFactory, error) {
		if string(raw) != `{"valid":true}` {
			return nil, errors.New("bad configuration")
		}
		return func() (appdir.Provider, error) { t.Fatal("API loaded lifecycle credentials"); return nil, nil }, nil
	}, ConfigureVerifier: func(json.RawMessage, func(string) string) (string, registry.WorkerVerifier, error) {
		loaded++
		return "test:one", nil, errors.New("would load observer credentials")
	}}}
	path := filepath.Join(t.TempDir(), "providers.json")
	raw := `{"profiles":[{"name":"one","provider":"test","pricing":{},"config":{"valid":true}},{"name":"two","provider":"test","pricing":{},"config":{"valid":false}}]}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := workerProfileCatalog(path, func(string) string { return "" }, adapters); err == nil || loaded != 0 {
		t.Fatalf("invalid catalog loaded credentials %d %v", loaded, err)
	}
}
