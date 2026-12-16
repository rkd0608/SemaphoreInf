package appdir

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Console reads (ADR-102): small, organization-scoped views of what is live now, built for the
// console and the CLI. Every read goes through orgTx with apps:read, and an app-scoped service
// key is held to its app.

const (
	consolePage        = 50
	consoleReadTimeout = 5 * time.Second
	// consoleStoppedWindow is how long a stopped worker stays in the fleet list.
	consoleStoppedWindow = time.Hour
)

// ConsoleEvent is one outbox event, with internal names removed.
type ConsoleEvent struct {
	ID       int64          `json:"id"`
	At       time.Time      `json:"at"`
	Kind     string         `json:"kind"`
	App      string         `json:"app"`
	Revision string         `json:"revision,omitempty"`
	Subject  string         `json:"subject"`
	Fields   map[string]any `json:"fields"`
}

// internalEventFields name platform internals a tenant has no use for.
var internalEventFields = []string{"gateway", "cluster"}

func projectEvent(e ConsoleEvent, raw []byte) (ConsoleEvent, error) {
	e.Fields = map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &e.Fields); err != nil {
			return e, fmt.Errorf("event %d fields: %w", e.ID, err)
		}
	}
	for _, k := range internalEventFields {
		delete(e.Fields, k)
	}
	return e, nil
}

// ConsoleSummary is what is live now.
type ConsoleSummary struct {
	Sessions struct {
		Waiting   int `json:"waiting"`
		Connected int `json:"connected"`
	} `json:"sessions"`
	Workers     map[string]int `json:"workers"`
	AppsServing int            `json:"apps_serving"`
	// Latency is measured by the gateways over the last 15 minutes (ADR-107); nil fields mean no
	// session produced the measure in that window.
	Latency ConsoleLatency `json:"latency"`
	At      time.Time      `json:"at"`
}

// ConsoleLatency summarizes gateway measurements across recent sessions.
type ConsoleLatency struct {
	FirstOutputP50MS *float64 `json:"first_output_p50_ms,omitempty"`
	FirstOutputP95MS *float64 `json:"first_output_p95_ms,omitempty"`
	ReplyP50MS       *float64 `json:"reply_p50_ms,omitempty"`
	Sessions         int      `json:"sessions"`
}

// latencyWindow is how far back the summary's latency looks.
const latencyWindow = "interval '15 minutes'"

// ConsoleScope authorizes an organization read and returns the app it is held to ("" for all).
func (s *Store) ConsoleScope(ctx context.Context, token, org, app string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, consoleReadTimeout)
	defer cancel()
	var scoped string
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(_ pgx.Tx, actor orgActor) error {
		var err error
		scoped, err = actor.scopedApp(app)
		return err
	})
	return scoped, err
}

func (s *Store) consoleRead(ctx context.Context, token, org, app string, run func(pgx.Tx, string) error) error {
	ctx, cancel := context.WithTimeout(ctx, consoleReadTimeout)
	defer cancel()
	return s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		return run(tx, scoped)
	})
}

// ConsoleSummary counts live sessions, workers by phase and apps with a ready replica.
func (s *Store) ConsoleSummary(ctx context.Context, token, org, app string) (ConsoleSummary, error) {
	var out ConsoleSummary
	out.Workers = map[string]int{}
	err := s.consoleRead(ctx, token, org, app, func(tx pgx.Tx, scoped string) error {
		if err := tx.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE state='admitted'), count(*) FILTER (WHERE state='connected'), clock_timestamp()
FROM app_sessions WHERE tenant_id=$1 AND ($2='' OR app=$2) AND state<>'ended'`, org, scoped).
			Scan(&out.Sessions.Waiting, &out.Sessions.Connected, &out.At); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY first_output_ms),
       percentile_cont(0.95) WITHIN GROUP (ORDER BY first_output_ms),
       percentile_cont(0.5) WITHIN GROUP (ORDER BY reply_p50_ms),
       count(first_output_ms)::int
FROM app_sessions
WHERE tenant_id=$1 AND ($2='' OR (app=$2 AND admitted_at>=`+incarnationStart("$1", "$2")+`)) AND admitted_at > clock_timestamp() - `+latencyWindow+`
  AND (first_output_ms IS NOT NULL OR reply_p50_ms IS NOT NULL)`, org, scoped).
			Scan(&out.Latency.FirstOutputP50MS, &out.Latency.FirstOutputP95MS, &out.Latency.ReplyP50MS, &out.Latency.Sessions); err != nil {
			return err
		}
		workers, err := consoleWorkers(ctx, tx, org, scoped, "")
		if err != nil {
			return err
		}
		serving := map[string]bool{}
		for _, w := range workers {
			if w.Phase == "stopped" || w.Phase == "failed" || w.Phase == "lost" {
				continue
			}
			out.Workers[w.Phase]++
			if w.Phase == "ready" || w.Phase == "idle" {
				serving[w.App] = true
			}
		}
		out.AppsServing = len(serving)
		return nil
	})
	return out, err
}

// ConsoleSession is one session as the console shows it.
type ConsoleSession struct {
	ID         string     `json:"id"`
	App        string     `json:"app"`
	Revision   string     `json:"revision,omitempty"`
	Worker     string     `json:"worker,omitempty"`
	State      string     `json:"state"`
	AdmittedAt time.Time  `json:"admitted_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
	EndReason  string     `json:"end_reason,omitempty"`
	Moved      bool       `json:"moved"`
	// Timing is the gateway's measurement (ADR-107), present once the app has answered.
	Timing *SessionMeasures `json:"timing,omitempty"`
	Events []ConsoleEvent   `json:"events,omitempty"`
}

// SessionMeasures is one session's gateway measurement, as stored.
type SessionMeasures struct {
	FirstOutputMS   *int  `json:"first_output_ms,omitempty"`
	FirstResponseMS *int  `json:"first_response_ms,omitempty"`
	Replies         *int  `json:"replies,omitempty"`
	ReplyP50MS      *int  `json:"reply_p50_ms,omitempty"`
	ReplyP95MS      *int  `json:"reply_p95_ms,omitempty"`
	ReplyMaxMS      *int  `json:"reply_max_ms,omitempty"`
	MaxStallMS      *int  `json:"max_stall_ms,omitempty"`
	ReplyMS         []int `json:"reply_ms,omitempty"`
}

// ConsoleSessionPage is a newest-first page; Next is the cursor for the following page.
type ConsoleSessionPage struct {
	Sessions []ConsoleSession `json:"sessions"`
	Next     string           `json:"next,omitempty"`
}

type sessionCursor struct {
	At time.Time `json:"at"`
	ID string    `json:"id"`
}

func encodeSessionCursor(c sessionCursor) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// ParseSessionCursor checks a cursor from a client.
func ParseSessionCursor(text string) (time.Time, string, error) {
	if text == "" {
		return time.Time{}, "", nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(text)
	var c sessionCursor
	if err != nil || len(raw) > 256 || json.Unmarshal(raw, &c) != nil || c.At.IsZero() || !appcontrol.ValidSessionID(c.ID) {
		return time.Time{}, "", fmt.Errorf("%w: invalid cursor", ErrInvalid)
	}
	return c.At, c.ID, nil
}

const consoleSessionColumns = `session_id, app, COALESCE(org_revision_id,''), COALESCE(allocation_id, replica_agent.agent_id, ''),
state, admitted_at, started_at, ended_at, COALESCE(end_reason,''), rerouted_from IS NOT NULL,
first_output_ms, first_response_ms, replies, reply_p50_ms, reply_p95_ms, reply_max_ms, max_stall_ms, reply_ms`

const consoleSessionFrom = `app_sessions
LEFT JOIN LATERAL (SELECT agent_id FROM app_replicas r WHERE r.replica_id=app_sessions.replica_id) replica_agent ON true`

func scanConsoleSession(row pgx.Row) (ConsoleSession, error) {
	var c ConsoleSession
	var m SessionMeasures
	var replies []byte
	err := row.Scan(&c.ID, &c.App, &c.Revision, &c.Worker, &c.State, &c.AdmittedAt, &c.StartedAt, &c.EndedAt, &c.EndReason, &c.Moved,
		&m.FirstOutputMS, &m.FirstResponseMS, &m.Replies, &m.ReplyP50MS, &m.ReplyP95MS, &m.ReplyMaxMS, &m.MaxStallMS, &replies)
	if err != nil {
		return c, err
	}
	if len(replies) > 0 {
		if err := json.Unmarshal(replies, &m.ReplyMS); err != nil {
			return c, fmt.Errorf("session %s reply times: %w", c.ID, err)
		}
	}
	if m.FirstOutputMS != nil || m.Replies != nil {
		c.Timing = &m
	}
	return c, nil
}

// ConsoleSessions lists sessions newest first. state is "live", "ended" or "" for both.
func (s *Store) ConsoleSessions(ctx context.Context, token, org, app, state, cursor string) (ConsoleSessionPage, error) {
	var page ConsoleSessionPage
	if state != "" && state != "live" && state != "ended" {
		return page, fmt.Errorf("%w: state must be live or ended", ErrInvalid)
	}
	beforeAt, beforeID, err := ParseSessionCursor(cursor)
	if err != nil {
		return page, err
	}
	err = s.consoleRead(ctx, token, org, app, func(tx pgx.Tx, scoped string) error {
		rows, err := tx.Query(ctx, `SELECT `+consoleSessionColumns+` FROM `+consoleSessionFrom+`
WHERE tenant_id=$1 AND ($2='' OR (app=$2 AND admitted_at>=`+incarnationStart("$1", "$2")+`))
  AND ($3='' OR ($3='live' AND state<>'ended') OR ($3='ended' AND state='ended'))
  AND ($4::timestamptz IS NULL OR (admitted_at, session_id) < ($4, $5))
ORDER BY admitted_at DESC, session_id DESC LIMIT $6`,
			org, scoped, state, nullTime(beforeAt), beforeID, consolePage+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, err := scanConsoleSession(rows)
			if err != nil {
				return err
			}
			page.Sessions = append(page.Sessions, c)
		}
		return rows.Err()
	})
	if len(page.Sessions) > consolePage {
		page.Sessions = page.Sessions[:consolePage]
		last := page.Sessions[consolePage-1]
		page.Next = encodeSessionCursor(sessionCursor{At: last.AdmittedAt, ID: last.ID})
	}
	if page.Sessions == nil {
		page.Sessions = []ConsoleSession{}
	}
	return page, err
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// ConsoleSession returns one session with its events, oldest first.
func (s *Store) ConsoleSession(ctx context.Context, token, org, app, session string) (ConsoleSession, error) {
	var out ConsoleSession
	if !appcontrol.ValidSessionID(session) {
		return out, ErrNotFound
	}
	err := s.consoleRead(ctx, token, org, app, func(tx pgx.Tx, scoped string) error {
		var err error
		out, err = scanConsoleSession(tx.QueryRow(ctx, `SELECT `+consoleSessionColumns+` FROM `+consoleSessionFrom+`
WHERE session_id=$1 AND tenant_id=$2 AND ($3='' OR (app=$3 AND admitted_at>=`+incarnationStart("$2", "$3")+`))`, session, org, scoped))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out.Events, err = consoleEvents(ctx, tx, `tenant_id=$1 AND subject=$2 ORDER BY event_id`, org, session)
		return err
	})
	return out, err
}

func consoleEvents(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]ConsoleEvent, error) {
	rows, err := tx.Query(ctx, `SELECT event_id, at, kind, app, revision, subject, fields FROM app_events WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConsoleEvent{}
	for rows.Next() {
		var e ConsoleEvent
		var raw []byte
		if err := rows.Scan(&e.ID, &e.At, &e.Kind, &e.App, &e.Revision, &e.Subject, &raw); err != nil {
			return nil, err
		}
		if e, err = projectEvent(e, raw); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ConsoleActivityPage is a newest-first page of events; Next is the before value for the next page.
type ConsoleActivityPage struct {
	Events []ConsoleEvent `json:"events"`
	Next   int64          `json:"next,omitempty"`
}

// ConsoleActivity lists an organization's events newest first, before an event ID (0: latest).
func (s *Store) ConsoleActivity(ctx context.Context, token, org, app string, before int64) (ConsoleActivityPage, error) {
	var page ConsoleActivityPage
	if before < 0 {
		return page, fmt.Errorf("%w: invalid before", ErrInvalid)
	}
	err := s.consoleRead(ctx, token, org, app, func(tx pgx.Tx, scoped string) error {
		var err error
		page.Events, err = consoleEvents(ctx, tx,
			`tenant_id=$1 AND ($2='' OR (app=$2 AND at>=`+incarnationStart("$1", "$2")+`)) AND ($3=0 OR event_id<$3) ORDER BY event_id DESC LIMIT $4`,
			org, scoped, before, consolePage+1)
		return err
	})
	if len(page.Events) > consolePage {
		page.Events = page.Events[:consolePage]
		page.Next = page.Events[consolePage-1].ID
	}
	return page, err
}

// ConsoleWorker is one worker (an allocation) and the replica it serves.
type ConsoleWorker struct {
	ID            string     `json:"id"`
	App           string     `json:"app"`
	Revision      string     `json:"revision,omitempty"`
	Phase         string     `json:"phase"`
	Profile       string     `json:"profile,omitempty"`
	Placement     string     `json:"placement,omitempty"`
	Slots         int        `json:"slots"`
	Busy          int        `json:"busy"`
	LaunchedAt    time.Time  `json:"launched_at"`
	StoppedAt     *time.Time `json:"stopped_at,omitempty"`
	ReleaseReason string     `json:"release_reason,omitempty"`
	// GPU is the latest reading from the worker's agent (ADR-107); the trend only for one worker.
	GPU    *WorkerGPU     `json:"gpu,omitempty"`
	Events []ConsoleEvent `json:"events,omitempty"`
	// Launch is the worker's first launch, milestone by milestone, on detail reads only.
	Launch *AllocationLaunch `json:"launch,omitempty"`
	// Devices is the GPU set a shared-host worker holds, with each GPU's health (Plan 38 M7).
	// A quarantined GPU stays listed until the host's cleanup releases the set.
	Devices []WorkerDevice `json:"devices,omitempty"`
}

// WorkerDevice is one GPU of a worker's set.
type WorkerDevice struct {
	UUID      string     `json:"uuid"`
	Health    string     `json:"health"`
	Reason    string     `json:"reason,omitempty"`
	ChangedAt *time.Time `json:"changed_at,omitempty"`
}

// workerPhase reduces the ledger state and the replica state to one word for the console.
func workerPhase(ledger, replica string, held int, suspect bool) string {
	switch ledger {
	case "intent":
		return "launching"
	case "terminating":
		return "stopping"
	case "terminated", "absent":
		return "stopped"
	case "failed":
		return "failed"
	}
	// running or unknown: the replica says what the worker is doing.
	switch {
	case replica == "":
		return "starting"
	case suspect && (replica == "ready" || replica == "draining"):
		return "suspect"
	case replica == "ready" && held == 0:
		return "idle"
	case replica == "ready":
		return "ready"
	case replica == "draining", replica == "recycling":
		return "draining"
	case replica == "lost", replica == "failed":
		return replica
	case replica == "removed":
		return "stopping"
	default:
		return "starting"
	}
}

func consoleWorkers(ctx context.Context, tx pgx.Tx, org, app, worker string) ([]ConsoleWorker, error) {
	rows, err := tx.Query(ctx, `
SELECT a.allocation_id, a.app, COALESCE(a.org_revision_id,''), a.state, a.profile_id, a.placement,
       a.created_at, a.released_at, a.release_reason,
       COALESCE(r.state,''), COALESCE(r.capacity,0), COALESCE(r.held,0), r.suspect_at IS NOT NULL,
       g.sampled_at, g.gpus, CASE WHEN $3<>'' THEN g.history END
FROM app_allocations a
LEFT JOIN LATERAL (
  SELECT state, capacity, held, suspect_at FROM app_replicas
  WHERE agent_id=a.allocation_id ORDER BY updated_at DESC LIMIT 1) r ON true
LEFT JOIN app_worker_gpu g ON g.allocation_id=a.allocation_id AND a.state IN ('running','unknown')
WHERE a.org_id=$1 AND ($2='' OR (a.app=$2 AND a.created_at>=`+incarnationStart("$1", "$2")+`)) AND ($3='' OR a.allocation_id=$3)
  AND ($3<>'' OR a.state IN ('intent','running','unknown','terminating')
       OR a.updated_at > clock_timestamp() - make_interval(secs => $4::float8))
ORDER BY a.created_at DESC LIMIT 500`, org, app, worker, consoleStoppedWindow.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConsoleWorker{}
	for rows.Next() {
		var w ConsoleWorker
		var ledger, replica string
		var suspect bool
		var sampled *time.Time
		var gpus, history []byte
		if err := rows.Scan(&w.ID, &w.App, &w.Revision, &ledger, &w.Profile, &w.Placement, &w.LaunchedAt,
			&w.StoppedAt, &w.ReleaseReason, &replica, &w.Slots, &w.Busy, &suspect, &sampled, &gpus, &history); err != nil {
			return nil, err
		}
		var err error
		if w.GPU, err = scanWorkerGPU(sampled, gpus, history); err != nil {
			return nil, err
		}
		w.Phase = workerPhase(ledger, replica, w.Busy, suspect)
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, workerDevices(ctx, tx, out)
}

// workerDevices attaches each listed worker's GPU set. Only the workers already read for this
// org are looked up. A database without host tables (dedicated workers only) has none.
func workerDevices(ctx context.Context, tx pgx.Tx, workers []ConsoleWorker) error {
	if len(workers) == 0 {
		return nil
	}
	var present bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
WHERE table_schema=current_schema() AND table_name='app_host_devices' AND column_name='health')`).Scan(&present); err != nil || !present {
		return err
	}
	ids := make([]string, len(workers))
	at := make(map[string]int, len(workers))
	for i, w := range workers {
		ids[i] = w.ID
		at[w.ID] = i
	}
	rows, err := tx.Query(ctx, `SELECT allocation_id, gpu_uuid, health, health_reason, health_changed_at
FROM app_host_devices WHERE allocation_id = ANY($1) ORDER BY allocation_id, gpu_uuid`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var d WorkerDevice
		if err := rows.Scan(&id, &d.UUID, &d.Health, &d.Reason, &d.ChangedAt); err != nil {
			return err
		}
		w := &workers[at[id]]
		w.Devices = append(w.Devices, d)
	}
	return rows.Err()
}

// ConsoleWorkers lists workers that are up, and those that stopped within the last hour.
func (s *Store) ConsoleWorkers(ctx context.Context, token, org, app string) ([]ConsoleWorker, error) {
	var out []ConsoleWorker
	err := s.consoleRead(ctx, token, org, app, func(tx pgx.Tx, scoped string) error {
		var err error
		out, err = consoleWorkers(ctx, tx, org, scoped, "")
		return err
	})
	return out, err
}

// ConsoleWorker returns one worker with its events and its replicas' events, oldest first.
func (s *Store) ConsoleWorker(ctx context.Context, token, org, app, worker string) (ConsoleWorker, error) {
	var out ConsoleWorker
	if worker == "" || len(worker) > 200 || strings.ContainsAny(worker, " /\\") {
		return out, ErrNotFound
	}
	err := s.consoleRead(ctx, token, org, app, func(tx pgx.Tx, scoped string) error {
		found, err := consoleWorkers(ctx, tx, org, scoped, worker)
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return ErrNotFound
		}
		out = found[0]
		out.Events, err = consoleEvents(ctx, tx, `tenant_id=$1 AND (subject=$2 OR subject IN (
  SELECT replica_id FROM app_replicas WHERE agent_id=$2)) ORDER BY event_id`, org, worker)
		return err
	})
	if err != nil {
		return out, err
	}
	out.Launch, err = s.allocationLaunch(ctx, worker)
	return out, err
}
