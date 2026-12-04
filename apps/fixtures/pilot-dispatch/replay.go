package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/semaphoreinf/platform/pkg/sessionclient"
)

type offer struct {
	ID          string `json:"id"`
	AtMS        int    `json:"at_ms"`
	Route       string `json:"route"`
	WaitMS      int    `json:"wait_ms"`
	CancelAfter int    `json:"cancel_after_ms,omitempty"`
	HoldMS      int    `json:"hold_ms"`
	Rounds      int    `json:"rounds,omitempty"`
	Direct      string `json:"direct"`
	Managed     string `json:"managed"`
}

type trace struct {
	MaxLatenessMS int                `json:"max_arrival_lateness_ms"`
	Offers        []offer            `json:"offers"`
	Budget        *concurrencyBudget `json:"concurrency_budget,omitempty"`
}

type turnResult struct {
	EndOfInput      time.Time `json:"end_of_input"`
	FirstAudio      time.Time `json:"first_audio"`
	FirstAudioMS    float64   `json:"first_audio_ms"`
	ValidatedFrames int       `json:"validated_frames"`
	MaxFrameGapMS   float64   `json:"max_frame_gap_ms"`
	ReplyEndedAt    time.Time `json:"reply_ended_at,omitzero"`
	Complete        bool      `json:"complete"`
}

type observation struct {
	ID             string       `json:"id"`
	ScheduledAt    time.Time    `json:"scheduled_at"`
	StartedAt      time.Time    `json:"started_at,omitzero"`
	UpgradeAt      time.Time    `json:"upgrade_requested_at,omitzero"`
	AdmittedAt     time.Time    `json:"admitted_at,omitzero"`
	EndedAt        time.Time    `json:"ended_at"`
	Outcome        string       `json:"outcome"`
	Expected       string       `json:"expected"`
	SessionID      string       `json:"session_id,omitempty"`
	Generation     string       `json:"generation,omitempty"`
	Revision       string       `json:"revision,omitempty"`
	HTTPStatus     int          `json:"http_status,omitempty"`
	Refusal        string       `json:"refusal,omitempty"`
	RetryAfterMS   int64        `json:"retry_after_ms,omitempty"`
	ArrivalLateMS  float64      `json:"arrival_lateness_ms"`
	OfferToAudioMS *float64     `json:"offer_to_first_audio_ms,omitempty"`
	Turns          []turnResult `json:"turns,omitempty"`
}

type receipt struct {
	Arm         string             `json:"arm"`
	TraceSHA256 string             `json:"trace_sha256"`
	CatalogSHA  string             `json:"catalog_sha256"`
	Pass        bool               `json:"pass"`
	Offers      []observation      `json:"offers"`
	Metrics     concurrencyMetrics `json:"concurrency"`
}

type dialCall func(context.Context, *observation) (*websocket.Conn, string, error)

func readTrace(path string) (trace, string, error) {
	var t trace
	f, err := os.Open(path)
	if err != nil {
		return t, "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 128<<10))
	if err != nil || len(raw) == 128<<10 {
		return t, "", errors.New("trace exceeds its read bound")
	}
	if err := decodeJSON(raw, &t); err != nil {
		return t, "", err
	}
	if len(t.Offers) == 0 || len(t.Offers) > 256 || t.MaxLatenessMS < 1 || t.MaxLatenessMS > 100 || !t.Budget.valid() {
		return t, "", errors.New("invalid trace bounds")
	}
	seen := make(map[string]bool, len(t.Offers))
	last := 0
	for _, o := range t.Offers {
		if o.ID == "" || len(o.ID) > 64 || seen[o.ID] || o.AtMS < last || o.AtMS > 3600000 ||
			(o.Route != "east" && o.Route != "west") || o.WaitMS < 800 || o.WaitMS > 60000 ||
			o.CancelAfter < 0 || o.CancelAfter >= o.WaitMS || o.HoldMS < 0 || o.HoldMS > 50000 ||
			o.Rounds < 0 || o.Rounds > maxRounds ||
			!expectedOutcome(o.Direct) || !expectedOutcome(o.Managed) {
			return t, "", fmt.Errorf("invalid offer %q", o.ID)
		}
		seen[o.ID], last = true, o.AtMS
	}
	return t, fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func expectedOutcome(s string) bool {
	return s == "served" || s == "refused" || s == "cancelled"
}

func replay(ctx context.Context, tones catalog, t trace, digest, arm, wantRevision string, dials ...dialCall) receipt {
	out := receipt{Arm: arm, TraceSHA256: digest, CatalogSHA: tones.digest, Pass: true, Offers: make([]observation, len(t.Offers))}
	start := time.Now().Add(25 * time.Millisecond)
	var group sync.WaitGroup
	for index, o := range t.Offers {
		group.Go(func() {
			row := observation{ID: o.ID, ScheduledAt: start.Add(time.Duration(o.AtMS) * time.Millisecond), Expected: o.Direct}
			if arm == "managed" {
				row.Expected = o.Managed
			}
			if wait(ctx, time.Until(row.ScheduledAt)) && ctx.Err() == nil {
				runOffer(ctx, tones, o, wantRevision, dials[index%len(dials)], &row)
			} else {
				row.Outcome = "not_offered"
			}
			row.EndedAt = time.Now()
			out.Offers[index] = row
		})
	}
	group.Wait()
	served := 0
	seen := make(map[string]bool)
	for _, row := range out.Offers {
		if row.Outcome == "served" {
			served++
		}
		if row.Outcome != row.Expected || row.ArrivalLateMS > float64(t.MaxLatenessMS) ||
			(row.SessionID != "" && seen[row.SessionID]) ||
			(row.Expected == "refused" && (row.SessionID != "" || row.RetryAfterMS == 0 ||
				(row.HTTPStatus == http.StatusServiceUnavailable && row.Refusal != "capacity_busy" && row.Refusal != "capacity_starting"))) {
			out.Pass = false
		}
		seen[row.SessionID] = true
	}

	out.Metrics = measureConcurrency(out.Offers, t.Budget)
	out.Pass = out.Pass && served > 0 && (out.Metrics.WithinBudget == nil || *out.Metrics.WithinBudget)
	return out
}

func runOffer(ctx context.Context, tones catalog, o offer, wantRevision string, dial dialCall, row *observation) {
	row.StartedAt = time.Now()
	row.ArrivalLateMS = milliseconds(row.StartedAt.Sub(row.ScheduledAt))
	join, deadline := context.WithTimeout(ctx, time.Duration(o.WaitMS)*time.Millisecond)
	defer deadline()
	// A cancellation stays distinct from the caller's overall admission deadline.
	join, abandon := context.WithCancel(join)
	defer abandon()
	if o.CancelAfter > 0 {
		timer := time.AfterFunc(time.Duration(o.CancelAfter)*time.Millisecond, abandon)
		defer timer.Stop()
	}
	conn, id, err := dial(join, row)
	row.SessionID = id
	if err != nil {
		var refusal sessionclient.UpgradeError
		switch {
		case errors.As(err, &refusal):
			row.HTTPStatus, row.Refusal = refusal.Status, refusal.Code
			row.RetryAfterMS, row.SessionID = refusal.RetryAfter.Milliseconds(), refusal.SessionID
			row.Outcome = "setup_failed"
			if refusal.Status == http.StatusTooManyRequests || refusal.Status == http.StatusServiceUnavailable {
				row.Outcome = "refused"
			}
		case errors.Is(join.Err(), context.DeadlineExceeded):
			row.Outcome = "admission_timeout"
		case errors.Is(join.Err(), context.Canceled):
			row.Outcome = "cancelled"
		default:
			row.Outcome = "setup_failed"
		}
		return
	}
	abandon()
	defer conn.CloseNow()
	conn.SetReadLimit(1024)
	row.AdmittedAt = time.Now()
	row.Outcome = "media_failed"
	rounds := max(1, o.Rounds)
	finish, cancel := context.WithTimeout(ctx, time.Duration(o.HoldMS)*time.Millisecond+time.Duration(rounds)*3*time.Second+7*time.Second)
	defer cancel()
	hello, err := receiveMessage(finish, conn)
	if err != nil || hello.Type != "ready" || hello.Turn != 0 || hello.Generation == "" ||
		hello.Revision != wantRevision || hello.Catalog != tones.digest {
		return
	}
	row.Generation, row.Revision = hello.Generation, hello.Revision
	for round := range rounds {
		for index, command := range []string{o.Route, "confirm"} {
			reply := o.Route + []string{"_selected", "_dispatched"}[index]
			sample := checkTurn(finish, conn, tones, round*2+index+1, command, reply)
			row.Turns = append(row.Turns, sample)
			if !sample.Complete {
				return
			}
			if round == 0 && index == 0 {
				value := milliseconds(sample.FirstAudio.Sub(row.ScheduledAt))
				row.OfferToAudioMS = &value
			}
		}
	}
	// An early disconnect during the hold is an outcome even after useful output.
	hold, stop := context.WithTimeout(finish, time.Duration(o.HoldMS)*time.Millisecond)
	defer stop()
	if o.HoldMS > 0 {
		// Read with a bounded context would close the WebSocket when the hold expires.
		// Let the peer's read loop run through CloseRead and use the timer independently.
		closed := conn.CloseRead(finish)
		select {
		case <-hold.Done():
			if finish.Err() != nil || closed.Err() != nil {
				row.Outcome = "disconnected"
				return
			}
		case <-closed.Done():
			row.Outcome = "disconnected"
			return
		}
	}
	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		row.Outcome = "disconnected"
		return
	}
	row.Outcome = "served"
}

func checkTurn(ctx context.Context, conn *websocket.Conn, tones catalog, turn int, command, reply string) turnResult {
	var result turnResult
	for frame := range inputFrames {
		if frame > 0 && !wait(ctx, frameTime) {
			return result
		}
		if err := conn.Write(ctx, websocket.MessageBinary, tones.tones[command]); err != nil {
			return result
		}
	}
	result.EndOfInput = time.Now()
	if writeMessage(ctx, conn, message{Type: "turn_end", Turn: turn}) != nil || expectMessage(ctx, conn, "reply", turn) != nil {
		return result
	}
	var last time.Time
	for index := range replyFrames {
		kind, frame, err := conn.Read(ctx)
		arrived := time.Now()
		if err != nil || kind != websocket.MessageBinary || !tones.matches(reply, frame) {
			return result
		}
		if index == 0 {
			result.FirstAudio = arrived
			result.FirstAudioMS = milliseconds(arrived.Sub(result.EndOfInput))
		} else {
			result.MaxFrameGapMS = max(result.MaxFrameGapMS, milliseconds(arrived.Sub(last)))
		}
		last = arrived
		result.ValidatedFrames++
	}
	result.Complete = expectMessage(ctx, conn, "reply_end", turn) == nil
	if result.Complete {
		result.ReplyEndedAt = time.Now()
	}
	return result
}

func milliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func safeURL(raw, secure, local string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" ||
		(u.Scheme != secure && (u.Scheme != local || !net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, errors.New("endpoint must use TLS or a numeric loopback address without credentials or query")
	}
	return u, nil
}

func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func directDial(endpoint string) dialCall {
	client := noRedirectClient()
	return func(ctx context.Context, row *observation) (*websocket.Conn, string, error) {
		row.UpgradeAt = time.Now()
		conn, response, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPClient: client})
		if err != nil && response != nil {
			return nil, "", sessionclient.RefusalFrom(response)
		}
		return conn, "", err
	}
}

func managedDial(endpoint, api, org, app, key string) dialCall {
	client := noRedirectClient()
	grantURL := strings.TrimRight(api, "/") + "/v1/orgs/" + url.PathEscape(org) + "/apps/" + url.PathEscape(app) + "/session-grants"
	return func(ctx context.Context, row *observation) (*websocket.Conn, string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, grantURL, strings.NewReader(`{"max_duration_s":120}`))
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			return nil, "", errors.New("session grant was refused by API")
		}
		var grant struct {
			Data struct {
				Token string `json:"token"`
			} `json:"data"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&grant); err != nil {
			return nil, "", err
		}
		row.UpgradeAt = time.Now()
		return sessionclient.DialWebSocket(ctx, endpoint, grant.Data.Token)
	}
}
