package main

import (
	"errors"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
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
