package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/telemetry"
)

// consoleSeries builds the API's chart reader (ADR-102); nil without a ClickHouse URL.
func consoleSeries(endpoint, database string, getenv func(string) string) (appapi.SeriesReader, error) {
	if strings.TrimSpace(endpoint) == "" {
		return nil, nil
	}
	user, password := getenv("SEMA_CLICKHOUSE_USER"), getenv("SEMA_CLICKHOUSE_PASSWORD")
	if (user == "") != (password == "") {
		return nil, errors.New("set both SEMA_CLICKHOUSE_USER and SEMA_CLICKHOUSE_PASSWORD, or neither")
	}
	reader, err := telemetry.NewClickHouse(endpoint, database, user, password)
	if err != nil {
		return nil, err
	}
	return reader, nil
}

// eventShipper builds the controller's outbox shipper (ADR-101). With no ClickHouse URL it only
// prunes, so the outbox stays bounded. Credentials come only from the process environment.
func eventShipper(store *appdir.Store, endpoint, database string, getenv func(string) string) (*telemetry.Shipper, error) {
	shipper := &telemetry.Shipper{Source: store}
	if strings.TrimSpace(endpoint) == "" {
		if getenv("SEMA_CLICKHOUSE_USER") != "" || getenv("SEMA_CLICKHOUSE_PASSWORD") != "" {
			return nil, errors.New("SEMA_CLICKHOUSE_USER or SEMA_CLICKHOUSE_PASSWORD is set without --clickhouse-url")
		}
		return shipper, nil
	}
	user, password := getenv("SEMA_CLICKHOUSE_USER"), getenv("SEMA_CLICKHOUSE_PASSWORD")
	if (user == "") != (password == "") {
		return nil, errors.New("set both SEMA_CLICKHOUSE_USER and SEMA_CLICKHOUSE_PASSWORD, or neither")
	}
	sink, err := telemetry.NewClickHouse(endpoint, database, user, password)
	if err != nil {
		return nil, err
	}
	shipper.Sink = sink
	return shipper, nil
}

// followReplicaOutput follows a replica's container output for the agent (ADR-103).
func followReplicaOutput(ctx context.Context, replica appcontrol.ManagedReplica, since time.Time, emit func(string, appdir.LogLine)) error {
	r, ok := replica.(interface {
		FollowOutput(context.Context, time.Time, func(string, agent.OutputLine)) error
	})
	if !ok {
		return errors.New("replica cannot follow its output")
	}
	return r.FollowOutput(ctx, since, func(incarnation string, l agent.OutputLine) {
		emit(incarnation, appdir.LogLine{At: l.At, Stream: l.Stream, Text: l.Text})
	})
}

// sampleHostGPUs reads this worker's devices for its agent (ADR-107).
func sampleHostGPUs(ctx context.Context) ([]appdir.GPUReading, error) {
	readings, err := agent.SampleGPUs(ctx, "nvidia-smi")
	if errors.Is(err, agent.ErrNoGPUTool) {
		return nil, fmt.Errorf("%w: %v", appdir.ErrNoGPUs, err)
	}
	if err != nil {
		return nil, err
	}
	out := make([]appdir.GPUReading, len(readings))
	for i, r := range readings {
		out[i] = appdir.GPUReading(r)
	}
	return out, nil
}

// sampleSetGPUs reports only one replica's GPU set on a shared host, so a replica never sees
// or is charged for a sibling's devices (Plan 38 M4). A CPU replica samples nothing.
func sampleSetGPUs(set []string) appdir.SampleGPUFunc {
	return func(ctx context.Context) ([]appdir.GPUReading, error) {
		if len(set) == 0 {
			return nil, appdir.ErrNoGPUs
		}
		all, err := agent.SampleGPUs(ctx, "nvidia-smi", set...)
		if errors.Is(err, agent.ErrNoGPUTool) {
			return nil, fmt.Errorf("%w: %v", appdir.ErrNoGPUs, err)
		}
		if err != nil {
			return nil, err
		}
		readings, err := agent.SetReadings(all, set)
		if err != nil {
			return nil, err
		}
		out := make([]appdir.GPUReading, len(readings))
		for i, r := range readings {
			out[i] = appdir.GPUReading(r)
		}
		return out, nil
	}
}

// The prepared worker's API client carries GPU samples (ADR-107).
var (
	_ appdir.GPUSampleDirectory = (*appapi.AgentClient)(nil)
	_ appdir.GPUSampleDirectory = (*appapi.PreparedWorkerClient)(nil)
)

// The durable gateway keeps its per-session measurements in the directory (ADR-107).
var _ gateway.AppTimingAuthority = (*appdir.Gateway)(nil)
