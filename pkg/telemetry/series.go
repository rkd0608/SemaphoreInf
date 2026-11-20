package telemetry

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"
)

// Windows a chart may ask for, each with its fixed bucket size (ADR-102). A request cannot ask
// for anything else, so no read scans more than a week of minute rollups.
var Windows = map[string]time.Duration{"1h": time.Minute, "6h": 5 * time.Minute, "24h": 15 * time.Minute, "7d": time.Hour}

var windowLength = map[string]time.Duration{"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}

// SeriesKinds are the event kinds a chart can show.
var SeriesKinds = []string{
	"session.admitted", "session.connected", "session.ended", "session.moved",
	"replica.suspect", "replica.lost", "worker.intent", "worker.running", "worker.failed", "worker.terminated",
}

// ErrBadWindow refuses a window outside Windows.
var ErrBadWindow = errors.New("telemetry: window must be 1h, 6h, 24h or 7d")

// Series is counts per bucket for each kind, zero-filled, oldest bucket first.
type Series struct {
	Window  string           `json:"window"`
	Step    int              `json:"step_seconds"`
	Buckets []time.Time      `json:"buckets"`
	Counts  map[string][]int `json:"counts"`
	// Latency holds per-bucket medians of the gateway's measurements (ADR-107), from sessions
	// that ended in the bucket; null where no session measured it.
	Latency map[string][]*float64 `json:"latency"`
}

// LatencySeries names the medians a chart can show, each from a session.ended field.
var LatencySeries = map[string]string{"first_output_p50_ms": "first_output_ms", "reply_p50_ms": "reply_p50_ms"}

// SeriesQuery selects one organization, optionally one app and revision.
type SeriesQuery struct {
	Org, App, Revision, Window string
	Now                        time.Time // zero: time.Now
}

// QueryParams runs a read with server-side parameters (param_<name>), never string building.
func (c *ClickHouse) QueryParams(ctx context.Context, query string, params map[string]string) ([]byte, error) {
	settings := url.Values{"output_format_json_quote_64bit_integers": {"0"}}
	for k, v := range params {
		settings.Set("param_"+k, v)
	}
	return c.do(ctx, query, nil, settings)
}

// Series reads per-bucket counts from the minute rollups.
func (c *ClickHouse) Series(ctx context.Context, q SeriesQuery) (Series, error) {
	step, ok := Windows[q.Window]
	if !ok {
		return Series{}, ErrBadWindow
	}
	now := q.Now
	if now.IsZero() {
		now = time.Now()
	}
	end := now.UTC().Truncate(step).Add(step) // the current, partial bucket is the last
	n := int(windowLength[q.Window] / step)
	start := end.Add(-time.Duration(n) * step)
	out := Series{Window: q.Window, Step: int(step.Seconds()), Buckets: make([]time.Time, n), Counts: map[string][]int{}}
	for i := range out.Buckets {
		out.Buckets[i] = start.Add(time.Duration(i) * step)
	}
	kinds, _ := json.Marshal(SeriesKinds)
	body, err := c.QueryParams(ctx, `
SELECT toUnixTimestamp(toStartOfInterval(minute, toIntervalSecond({step:UInt32}))) AS t, kind, uniqExactMerge(events) AS n
FROM `+c.database+`.`+MinuteTable+`
WHERE tenant_id = {org:String}
  AND ({app:String} = '' OR app = {app:String})
  AND ({revision:String} = '' OR revision = {revision:String})
  AND minute >= toDateTime({from:UInt32}, 'UTC') AND minute < toDateTime({to:UInt32}, 'UTC')
  AND kind IN {kinds:Array(String)}
GROUP BY t, kind
FORMAT JSONEachRow`, map[string]string{
		"step": strconv.Itoa(out.Step), "org": q.Org, "app": q.App, "revision": q.Revision,
		"from": strconv.FormatInt(start.Unix(), 10), "to": strconv.FormatInt(end.Unix(), 10),
		"kinds": string(bytes.ReplaceAll(kinds, []byte(`"`), []byte(`'`))),
	})
	if err != nil {
		return Series{}, err
	}
	for _, k := range SeriesKinds {
		out.Counts[k] = make([]int, n)
	}
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		var row struct {
			T    int64  `json:"t"`
			Kind string `json:"kind"`
			N    int    `json:"n"`
		}
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			return Series{}, fmt.Errorf("telemetry: series row: %w", err)
		}
		i := int((row.T - start.Unix()) / int64(out.Step))
		if counts, ok := out.Counts[row.Kind]; ok && i >= 0 && i < n {
			counts[i] += row.N
		}
	}
	if err := sc.Err(); err != nil {
		return Series{}, err
	}
	return out, c.latency(ctx, q, &out, start, end, n)
}

// latency fills per-bucket medians from the raw events. FINAL folds re-sent rows first.
func (c *ClickHouse) latency(ctx context.Context, q SeriesQuery, out *Series, start, end time.Time, n int) error {
	out.Latency = map[string][]*float64{}
	for name := range LatencySeries {
		out.Latency[name] = make([]*float64, n)
	}
	body, err := c.QueryParams(ctx, `
SELECT toUnixTimestamp(toStartOfInterval(at, toIntervalSecond({step:UInt32}))) AS t,
  quantileExactInclusiveIf(0.5)(JSONExtractFloat(fields, 'first_output_ms'), JSONHas(fields, 'first_output_ms')) AS first_output,
  countIf(JSONHas(fields, 'first_output_ms')) AS first_n,
  quantileExactInclusiveIf(0.5)(JSONExtractFloat(fields, 'reply_p50_ms'), JSONHas(fields, 'reply_p50_ms')) AS reply,
  countIf(JSONHas(fields, 'reply_p50_ms')) AS reply_n
FROM `+c.database+`.`+EventsTable+` FINAL
WHERE tenant_id = {org:String} AND kind = 'session.ended'
  AND ({app:String} = '' OR app = {app:String})
  AND ({revision:String} = '' OR revision = {revision:String})
  AND at >= fromUnixTimestamp64Micro({from:Int64}) AND at < fromUnixTimestamp64Micro({to:Int64})
GROUP BY t
FORMAT JSONEachRow`, map[string]string{
		"step": strconv.Itoa(out.Step), "org": q.Org, "app": q.App, "revision": q.Revision,
		"from": strconv.FormatInt(start.UnixMicro(), 10), "to": strconv.FormatInt(end.UnixMicro(), 10),
	})
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		var row struct {
			T           int64   `json:"t"`
			FirstOutput float64 `json:"first_output"`
			FirstN      int     `json:"first_n"`
			Reply       float64 `json:"reply"`
			ReplyN      int     `json:"reply_n"`
		}
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			return fmt.Errorf("telemetry: latency row: %w", err)
		}
		i := int((row.T - start.Unix()) / int64(out.Step))
		if i < 0 || i >= n {
			continue
		}
		if row.FirstN > 0 {
			v := row.FirstOutput
			out.Latency["first_output_p50_ms"][i] = &v
		}
		if row.ReplyN > 0 {
			v := row.Reply
			out.Latency["reply_p50_ms"][i] = &v
		}
	}
	return sc.Err()
}
