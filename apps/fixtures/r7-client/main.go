// The R7 customer-side fixture client. Model wire formats are fixtures, never platform code.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/sessionclient"
)

type result struct {
	SessionID     string    `json:"session_id"`
	Transcript    string    `json:"transcript,omitempty"`
	Text          string    `json:"text,omitempty"`
	FirstOutputMS float64   `json:"first_output_ms"`
	TotalMS       float64   `json:"total_ms"`
	Chunks        int       `json:"chunks"`
	ChunkAtMS     []float64 `json:"chunk_at_ms,omitempty"`
	Complete      bool      `json:"complete"`
}

func mint(ctx context.Context, origin, org, app string) (string, error) {
	body := bytes.NewBufferString(`{"max_duration_s":120}`)
	req, err := http.NewRequestWithContext(ctx, "POST", origin+"/v1/orgs/"+url.PathEscape(org)+"/apps/"+url.PathEscape(app)+"/session-grants", body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("SEMA_LOAD_SESSION_KEY"))
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("session grant request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("session grant refused: %d", resp.StatusCode)
	}
	var envelope struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&envelope); err != nil {
		return "", errors.New("invalid grant response")
	}
	if envelope.Data.Token == "" {
		return "", errors.New("empty session grant")
	}
	return envelope.Data.Token, nil
}

func transcriptEvent(raw []byte) (string, error) {
	var event struct {
		Type       string `json:"type"`
		Transcript string `json:"transcript"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return "", errors.New("invalid STT event")
	}
	if event.Type == "error" {
		return "", errors.New("STT returned an error event")
	}
	if event.Type == "conversation.item.input_audio_transcription.completed" {
		if strings.TrimSpace(event.Transcript) == "" {
			return "", errors.New("STT completed with empty text")
		}
		return event.Transcript, nil
	}
	return "", nil
}

// paddingNotice is the pinned Speaches 0.8.1 error for prefix_padding_ms. TurnDetection requires
// the field, yet session.update reports it as unsupported whenever turn_detection is set, and
// then applies the rest of the update.
const paddingNotice = "Specifying `session.turn_detection.prefix_padding_ms` is not supported."

// sessionUpdate configures transcription-only use. Speaches 0.8.1 rejects turn_detection=null
// (its PartialSession allows only TurnDetection or omission) and its default server VAD has
// create_response=true, which would start an LLM response after each transcript. A complete
// TurnDetection with create_response=false keeps the session transcription-only; the fixture
// still commits the buffer itself. Values mirror the Speaches session defaults.
func sessionUpdate(model string) []byte {
	setup, _ := json.Marshal(map[string]any{"type": "session.update", "session": map[string]any{
		"turn_detection": map[string]any{
			"type": "server_vad", "create_response": false, "threshold": 0.9,
			"prefix_padding_ms": 0, "silence_duration_ms": 550,
		},
		"input_audio_transcription": map[string]any{"model": model, "language": "en"},
	}})
	return setup
}

// setupEvent reports whether raw is session.updated. It fails on any error event other than the
// pinned prefix_padding_ms notice.
func setupEvent(raw []byte) (bool, error) {
	var event struct {
		Type  string `json:"type"`
		Error *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return false, errors.New("invalid STT setup event")
	}
	if event.Type == "error" {
		if event.Error != nil && event.Error.Type == "invalid_request_error" && strings.HasPrefix(event.Error.Message, paddingNotice) {
			return false, nil
		}
		return false, errors.New("STT rejected the session update")
	}
	return event.Type == "session.updated", nil
}

func speech(ctx context.Context, origin, app, grant, audio, model string) (result, error) {
	var out result
	f, err := os.Open(audio)
	if err != nil {
		return out, err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return out, err
	}
	defer func() { _ = gz.Close() }()
	pcm, err := io.ReadAll(io.LimitReader(gz, 8<<20))
	if err != nil || len(pcm) == 0 || len(pcm) >= 8<<20 {
		return out, errors.New("invalid bounded PCM fixture")
	}
	endpoint := "wss://" + strings.TrimPrefix(origin, "https://") + "/v1/apps/" + url.PathEscape(app) + "/sessions?intent=transcription&model=" + url.QueryEscape(model) + "&language=en"
	c, id, err := sessionclient.DialWebSocket(ctx, endpoint, grant)
	if err != nil {
		return out, err
	}
	defer func() { _ = c.CloseNow() }()
	c.SetReadLimit(2 << 20)
	out.SessionID = id
	start := time.Now()
	if err = c.Write(ctx, websocket.MessageText, sessionUpdate(model)); err != nil {
		return out, err
	}
	for {
		_, raw, readErr := c.Read(ctx)
		if readErr != nil {
			return out, errors.New("STT ended before session update")
		}
		updated, setupErr := setupEvent(raw)
		if setupErr != nil {
			return out, setupErr
		}
		if updated {
			break
		}
	}
	for _, message := range []any{
		map[string]any{"type": "input_audio_buffer.append", "audio": base64.StdEncoding.EncodeToString(pcm)},
		map[string]any{"type": "input_audio_buffer.commit"},
	} {
		raw, _ := json.Marshal(message)
		if err = c.Write(ctx, websocket.MessageText, raw); err != nil {
			return out, err
		}
	}
	for out.Transcript == "" {
		_, raw, err := c.Read(ctx)
		if err != nil {
			return out, errors.New("STT ended before transcription")
		}
		out.Transcript, err = transcriptEvent(raw)
		if err != nil {
			return out, err
		}
	}
	out.FirstOutputMS = float64(time.Since(start).Microseconds()) / 1000
	// Keep the session open across the agent's ten-second sample cadence.
	if left := 35*time.Second - time.Since(start); left > 0 {
		select {
		case <-time.After(left):
		case <-ctx.Done():
			return out, ctx.Err()
		}
	}
	if err = c.Close(websocket.StatusNormalClosure, "fixture complete"); err != nil {
		return out, err
	}
	out.TotalMS = float64(time.Since(start).Microseconds()) / 1000
	return out, nil
}

func completionEvent(raw []byte) (string, error) {
	var event struct {
		Choices []struct {
			Text string `json:"text"`
		} `json:"choices"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return "", errors.New("invalid LLM SSE event")
	}
	if len(event.Error) > 0 && string(event.Error) != "null" {
		return "", errors.New("LLM returned an error event")
	}
	var text string
	for _, c := range event.Choices {
		text += c.Text
	}
	return text, nil
}

func llm(ctx context.Context, origin, app, grant string) (result, error) {
	var out result
	body := strings.NewReader(`{"model":"r7","prompt":"Explain why the sky is blue in three sentences:","max_tokens":96,"temperature":0,"stream":true}`)
	start := time.Now()
	resp, id, err := sessionclient.StreamHTTP(ctx, origin+"/v1/apps/"+url.PathEscape(app)+"/stream", grant, "POST", "/v1/completions", "application/json", body)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	out.SessionID = id
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("LLM response status %d", resp.StatusCode)
	}
	scan := bufio.NewScanner(resp.Body)
	scan.Buffer(make([]byte, 4096), 2<<20)
	for scan.Scan() {
		line := scan.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			break
		}
		text, err := completionEvent([]byte(data))
		if err != nil {
			return out, err
		}
		if text == "" {
			continue
		}
		elapsed := float64(time.Since(start).Microseconds()) / 1000
		if out.Chunks == 0 {
			out.FirstOutputMS = elapsed
		}
		out.Chunks++
		out.ChunkAtMS = append(out.ChunkAtMS, elapsed)
		out.Text += text
		if len(out.Text) > 65536 {
			return out, errors.New("LLM output exceeds fixture bound")
		}
	}
	if scan.Err() != nil {
		return out, errors.New("LLM stream read failed")
	}
	// Consume the HTTP end, so usage settlement observes a completed stream.
	if _, err = io.Copy(io.Discard, resp.Body); err != nil {
		return out, errors.New("LLM stream did not finish")
	}
	out.TotalMS = float64(time.Since(start).Microseconds()) / 1000
	if strings.TrimSpace(out.Text) == "" || out.Chunks < 2 {
		return out, errors.New("no incremental useful LLM output")
	}
	return out, nil
}

func main() {
	mode := flag.String("mode", "", "speech or llm")
	origin := flag.String("origin", "", "hosted API origin")
	org := flag.String("org", "", "organization")
	app := flag.String("app", "", "fixture app")
	audio := flag.String("audio", "", "PCM gzip fixture")
	model := flag.String("model", "", "STT model ID")
	output := flag.String("out", "", "new JSON result path")
	flag.Parse()
	timeout := 3 * time.Minute
	if value := os.Getenv("SEMA_R7_PROBE_TIMEOUT"); value != "" {
		var err error
		timeout, err = time.ParseDuration(value)
		if err != nil || timeout <= 0 {
			fmt.Fprintln(os.Stderr, "invalid fixture probe timeout")
			os.Exit(1)
		}
	}
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signals, timeout)
	defer cancel()
	started := time.Now()
	grant, err := mint(ctx, *origin, *org, *app)
	var out result
	if err == nil {
		switch *mode {
		case "speech":
			out, err = speech(ctx, *origin, *app, grant, *audio, *model)
		case "llm":
			out, err = llm(ctx, *origin, *app, grant)
		default:
			err = errors.New("unknown fixture mode")
		}
	}
	out.Complete = err == nil
	if out.TotalMS == 0 {
		out.TotalMS = float64(time.Since(started).Microseconds()) / 1000
	}
	if writeErr := writeProbeResult(*output, out); writeErr != nil {
		fmt.Fprintln(os.Stderr, "could not write fixture report")
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func writeProbeResult(path string, out result) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(f).Encode(out), f.Close())
}
