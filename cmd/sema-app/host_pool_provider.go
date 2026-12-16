package main

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/registry"
)

// hostPoolAdapter is an explicit warm-capacity execution class. It cannot
// manufacture physical capacity, override image gates or destroy provider VMs.
func hostPoolAdapter(store *appdir.Store) controllerProviderAdapter {
	return controllerProviderAdapter{Version: registry.Version, Configure: func(raw json.RawMessage) (providerFactory, error) {
		var cfg reviewedHostPoolConfig
		if err := decodeProviderConfig(bytes.NewReader(raw), &cfg); err != nil {
			return nil, err
		}
		if err := cfg.validate(); err != nil {
			return nil, err
		}
		return func() (appdir.Provider, error) {
			if store == nil {
				return nil, errors.New("host pool requires the controller durable store")
			}
			return newReviewedHostPool(store, cfg)
		}, nil
	}}
}
