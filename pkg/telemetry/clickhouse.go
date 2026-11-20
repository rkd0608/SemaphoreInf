// Package telemetry copies the platform's events to ClickHouse for the console (ADR-101).
package telemetry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Error is a reply ClickHouse refused. Status 400 means the data was bad (a value it cannot
// parse or store); anything else is the server, its configuration or the network.
type Error struct {
	Status int
	Code   string
	Text   string
}

func (e *Error) Error() string {
	return fmt.Sprintf("clickhouse: HTTP %d (code %s): %s", e.Status, e.Code, e.Text)
}

// Rejected reports whether err is ClickHouse refusing the data itself.
func Rejected(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusBadRequest
}

// Ping checks that ClickHouse answers.
func (c *ClickHouse) Ping(ctx context.Context) error {
	_, err := c.do(ctx, "SELECT 1", nil, nil)
	return err
}

var databaseName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// ClickHouse talks to one database over ClickHouse's HTTP interface.
type ClickHouse struct {
	endpoint       *url.URL
	database       string
	user, password string
	client         *http.Client
}

// NewClickHouse validates the endpoint (http or https, no path, query or credentials in the
// URL) and the database name. Credentials come separately, from the process environment.
func NewClickHouse(endpoint, database, user, password string) (*ClickHouse, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("clickhouse: endpoint must be http(s)://host:port with nothing else")
	}
	if !databaseName.MatchString(database) {
		return nil, errors.New("clickhouse: invalid database name")
	}
	return &ClickHouse{
		endpoint: u, database: database, user: user, password: password,
		client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

// EventsTable is the raw event table. ReplacingMergeTree folds a re-sent event into one row:
// a duplicate has the same sorting key, which ends with the event ID. Readers count with FINAL
// or uniqExact(event_id). The insert deduplication token also drops a retried identical batch.
const EventsTable = "events"

// MinuteTable holds per-minute rollups by organization, app, revision and kind. It counts
// distinct event IDs, so a re-sent event never counts twice: read uniqExactMerge(events).
const MinuteTable = "events_minute"

func (c *ClickHouse) schema() []string {
	db := c.database
	return []string{
		`CREATE DATABASE IF NOT EXISTS ` + db,
		`CREATE TABLE IF NOT EXISTS ` + db + `.` + EventsTable + ` (
    event_id   UInt64,
    at         DateTime64(6, 'UTC'),
    kind       LowCardinality(String),
    tenant_id  String,
    app        String,
    revision   String,
    subject    String,
    fields     String,
    shipped_at DateTime64(6, 'UTC') DEFAULT now64(6)
) ENGINE = ReplacingMergeTree
PARTITION BY toYYYYMM(at)
ORDER BY (tenant_id, app, at, event_id)
SETTINGS non_replicated_deduplication_window = 1000`,
		`CREATE TABLE IF NOT EXISTS ` + db + `.` + MinuteTable + ` (
    minute    DateTime('UTC'),
    tenant_id String,
    app       String,
    revision  String,
    kind      LowCardinality(String),
    events    AggregateFunction(uniqExact, UInt64)
) ENGINE = AggregatingMergeTree
PARTITION BY toYYYYMM(minute)
ORDER BY (tenant_id, app, revision, kind, minute)`,
		`CREATE MATERIALIZED VIEW IF NOT EXISTS ` + db + `.` + MinuteTable + `_mv TO ` + db + `.` + MinuteTable + ` AS
SELECT toStartOfMinute(at) AS minute, tenant_id, app, revision, kind, uniqExactState(event_id) AS events
FROM ` + db + `.` + EventsTable + `
GROUP BY minute, tenant_id, app, revision, kind`,
	}
}

// EnsureSchema creates the database, the events table and its rollups if they are missing.
func (c *ClickHouse) EnsureSchema(ctx context.Context) error {
	for _, stmt := range c.schema() {
		if _, err := c.do(ctx, stmt, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// Insert writes a batch of events. token makes a retried identical batch a no-op.
func (c *ClickHouse) Insert(ctx context.Context, events []appdir.Event) error {
	if len(events) == 0 {
		return nil
	}
	var body bytes.Buffer
	ids := make([]string, len(events))
	for i, e := range events {
		row := map[string]any{
			"event_id": e.ID, "at": e.At.UTC().Format("2006-01-02 15:04:05.000000"), "kind": e.Kind,
			"tenant_id": e.TenantID, "app": e.App, "revision": e.Revision, "subject": e.Subject,
			"fields": string(e.Fields),
		}
		line, err := json.Marshal(row)
		if err != nil {
			return err
		}
		body.Write(line)
		body.WriteByte('\n')
		ids[i] = strconv.FormatInt(e.ID, 10)
	}
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	settings := url.Values{"insert_deduplication_token": {hex.EncodeToString(sum[:])}}
	_, err := c.do(ctx, "INSERT INTO "+c.database+"."+EventsTable+" FORMAT JSONEachRow", &body, settings)
	return err
}

// Query runs a read and returns its raw body (tests and the read API format their own).
func (c *ClickHouse) Query(ctx context.Context, query string) ([]byte, error) {
	return c.do(ctx, query, nil, nil)
}

func (c *ClickHouse) do(ctx context.Context, query string, body io.Reader, settings url.Values) ([]byte, error) {
	params := url.Values{"query": {query}}
	for k, v := range settings {
		params[k] = v
	}
	u := *c.endpoint
	u.Path = "/"
	u.RawQuery = params.Encode()
	method := http.MethodPost
	if body == nil {
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("clickhouse: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("clickhouse: read reply: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// The reply can quote the query; keep the error short and free of credentials.
		text := strings.TrimSpace(string(data))
		if len(text) > 300 {
			text = text[:300]
		}
		return nil, &Error{Status: resp.StatusCode, Code: resp.Header.Get("X-ClickHouse-Exception-Code"), Text: text}
	}
	return data, nil
}
