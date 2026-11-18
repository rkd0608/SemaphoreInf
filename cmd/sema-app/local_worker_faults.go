package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// localWorkerFaults make the local provider behave like a slow or failing cloud, for the local
// stack's fault workloads (Plan 20 phase 4). They are set with SEMA_LOCAL_WORKER_FAULTS on the
// controller and exist only on the local provider.
type localWorkerFaults struct {
	// BootDelay holds a created worker's process back, as an instance boots before its agent.
	BootDelay time.Duration
	// ListLag leaves a new worker out of listings, as a cloud listing lags behind a create.
	ListLag time.Duration
	// NoEnroll starts workers that claim another provider reference, so the API refuses their
	// enrollment and they never become ready.
	NoEnroll bool
}

const maxLocalWorkerFault = 10 * time.Minute

// parseLocalWorkerFaults reads "boot-delay=20s,list-lag=5s,no-enroll".
func parseLocalWorkerFaults(raw string) (localWorkerFaults, error) {
	var f localWorkerFaults
	if raw == "" {
		return f, nil
	}
	for _, item := range strings.Split(raw, ",") {
		name, value, hasValue := strings.Cut(strings.TrimSpace(item), "=")
		switch {
		case name == "no-enroll" && !hasValue:
			f.NoEnroll = true
		case (name == "boot-delay" || name == "list-lag") && hasValue:
			d, err := time.ParseDuration(value)
			if err != nil || d < 0 || d > maxLocalWorkerFault {
				return localWorkerFaults{}, fmt.Errorf("SEMA_LOCAL_WORKER_FAULTS %s must be a duration from 0 to 10m", name)
			}
			if name == "boot-delay" {
				f.BootDelay = d
			} else {
				f.ListLag = d
			}
		default:
			return localWorkerFaults{}, errors.New("SEMA_LOCAL_WORKER_FAULTS takes boot-delay=D, list-lag=D and no-enroll")
		}
	}
	return f, nil
}
