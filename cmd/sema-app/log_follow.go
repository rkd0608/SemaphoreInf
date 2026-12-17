package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

// Following an app's output live, like `modal app logs` (ADR-103, P22-A6).

type followOptions struct {
	since   int // replay window for the first connection, seconds
	json    bool
	out     io.Writer
	errOut  io.Writer
	backoff time.Duration // first reconnect wait; doubles to maxFollowBackoff
	idle    time.Duration // silence after which the connection is treated as dead
	// mode styles lines for a terminal (log_view.go); the zero mode prints them as before.
	mode term.Mode
}

const (
	maxFollowBackoff  = 30 * time.Second
	defaultFollowIdle = 45 * time.Second // three missed heartbeats
)

type followLine struct {
	At        time.Time `json:"t"`
	Stream    string    `json:"stream"`
	Text      string    `json:"text"`
	SessionID string    `json:"session_id,omitempty"`
}

type followBatch struct {
	Replica string       `json:"replica"`
	Lines   []followLine `json:"lines"`
	Dropped int          `json:"dropped"`
}

// errFollowEnded is a stream the server closed for good (access lost).
var errFollowEnded = errors.New("log stream ended")

// followAppLogs prints the app's output until ctx ends, reconnecting with the last event ID.
func followAppLogs(ctx context.Context, client *http.Client, base, org, app, token string, o followOptions) error {
	streaming := *client
	streaming.Timeout = 0 // the idle watchdog below bounds a dead connection instead
	if o.backoff <= 0 {
		o.backoff = time.Second
	}
	if o.idle <= 0 {
		o.idle = defaultFollowIdle
	}
	endpoint := base + "/v1/orgs/" + url.PathEscape(org) + "/apps/" + url.PathEscape(app) + "/logs/stream"
	lastID, wait := "", o.backoff
	for {
		connected, err := followOnce(ctx, &streaming, endpoint, token, &lastID, o)
		var httpErr cliHTTPError
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, errFollowEnded):
			return err
		case errors.As(err, &httpErr) && httpErr.status < 500:
			return err // refused: credentials, permission or a missing app
		}
		if connected {
			wait = o.backoff
		}
		if err != nil {
			_, _ = fmt.Fprintf(o.errOut, "log stream interrupted (%v); reconnecting in %s\n", err, wait)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(wait*2, maxFollowBackoff)
	}
}

// followOnce reads one connection. It reports whether the connection was accepted.
func followOnce(ctx context.Context, client *http.Client, endpoint, token string, lastID *string, o followOptions) (bool, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	target := endpoint
	if *lastID == "" && o.since > 0 {
		target += "?since=" + strconv.Itoa(o.since)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	if *lastID != "" {
		req.Header.Set("Last-Event-ID", *lastID)
	}
	connect := time.AfterFunc(min(10*time.Second, o.idle), func() { cancel(errors.New("no log stream response")) })
	resp, err := client.Do(req)
	connect.Stop()
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return false, cause
		}
		return false, errAPIUnreachable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		reason, code := apiErrorDetail(resp.Body)
		return false, cliHTTPError{api: "organization API", status: resp.StatusCode, reason: reason, code: code, requestID: responseRequestID(resp)}
	}
	watchdog := time.AfterFunc(o.idle, func() { cancel(errors.New("no data or heartbeat")) })
	defer watchdog.Stop()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var event, data, id string
	for sc.Scan() {
		watchdog.Reset(o.idle)
		line := sc.Text()
		if line != "" {
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "id":
				id = value
			case "event":
				event = value
			case "data":
				data = value
			}
			continue
		}
		if err := o.dispatch(event, data); err != nil {
			return true, err
		}
		if id != "" {
			*lastID = id
		}
		event, data, id = "", "", ""
	}
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return true, cause
	}
	return true, sc.Err()
}

func (o followOptions) dispatch(event, data string) error {
	switch event {
	case "log":
		var b followBatch
		if err := json.Unmarshal([]byte(data), &b); err != nil {
			return fmt.Errorf("unreadable log batch: %w", err)
		}
		for _, l := range b.Lines {
			if o.json {
				row := map[string]any{"t": l.At, "stream": l.Stream, "replica": b.Replica, "text": l.Text}
				if l.SessionID != "" {
					row["session_id"] = l.SessionID
				}
				encoded, _ := json.Marshal(row)
				_, _ = fmt.Fprintln(o.out, string(encoded))
				continue
			}
			if o.mode.Interactive {
				_, _ = fmt.Fprintln(o.out, styledLogLine(o.mode, b.Replica, l))
				continue
			}
			_, _ = fmt.Fprintf(o.out, "%s [%s %s] %s\n", l.At.UTC().Format("2006-01-02T15:04:05.000Z"), l.Stream, b.Replica, l.Text)
		}
		if b.Dropped > 0 {
			_, _ = fmt.Fprintf(o.errOut, "[%d lines dropped: the app wrote faster than its output limit]\n", b.Dropped)
		}
	case "gap":
		_, _ = fmt.Fprintln(o.errOut, "[some output was removed by its retention before it could be shown]")
	case "notice":
		var n struct {
			Hint string `json:"hint"`
		}
		_ = json.Unmarshal([]byte(data), &n)
		_, _ = fmt.Fprintln(o.errOut, n.Hint)
	case "end":
		if strings.Contains(data, "unauthorized") {
			return fmt.Errorf("%w: access to this app's logs was removed", errFollowEnded)
		}
		return errors.New("server closed the stream") // reconnect with the last event ID
	}
	return nil
}

// runFollowLogs resolves credentials like every organization command, then follows until
// interrupted.
func runFollowLogs(base, org, app, token string, o followOptions) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	setup, cancel := context.WithTimeout(ctx, 30*time.Second)
	client, token, err := organizationAPIClient(setup, base, token, osCLICredentials{})
	cancel()
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	if !o.json {
		o.mode = writerMode(o.out)
		if o.mode.Interactive {
			_, _ = fmt.Fprintln(o.out, o.mode.Header("logs", app+" · following · Ctrl-C to stop")+"\n")
		}
	}
	if err := followAppLogs(ctx, client, base, org, app, token, o); err != nil || ctx.Err() == nil {
		return err
	}
	return errInterrupted

}
