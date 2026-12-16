package modelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxSpeechBody bounds the JSON request.
	MaxSpeechBody  = 512 << 10
	speechPath     = "/v1/audio/speech"
	wavHeaderBytes = 44
	maxLabel       = 64
)

// SpeechRequest is the validated request: the public API names the model in the body, the
// console in the path. Only these fields reach the engine.
type SpeechRequest struct {
	Model    string `json:"model,omitempty"`
	Input    string `json:"input"`
	Voice    string `json:"voice,omitempty"`
	Language string `json:"language,omitempty"`
}

// RequestError is a request the caller must fix; Message is safe to show.
type RequestError struct {
	Status  int
	Message string
}

func (e *RequestError) Error() string { return e.Message }

func badRequest(format string, args ...any) error {
	return &RequestError{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...)}
}

// DecodeSpeech reads and checks one request body against the catalog. pathModel is the model
// named by the console's URL, or "" when the body must name it.
func DecodeSpeech(r io.Reader, catalog *Catalog, pathModel string) (SpeechRequest, Model, int, error) {
	var req SpeechRequest
	d := json.NewDecoder(io.LimitReader(r, MaxSpeechBody))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		return SpeechRequest{}, Model{}, 0, badRequest("body must be a JSON object with input, and optionally model, voice and language")
	}
	if pathModel != "" {
		if req.Model != "" && req.Model != pathModel {
			return SpeechRequest{}, Model{}, 0, badRequest("model in the body does not match the address")
		}
		req.Model = pathModel
	}
	if req.Model == "" {
		return SpeechRequest{}, Model{}, 0, badRequest("model is required")
	}
	model, ok := catalog.Model(req.Model)
	if !ok {
		return SpeechRequest{}, Model{}, 0, &RequestError{Status: http.StatusNotFound, Message: fmt.Sprintf("no model %q in the catalog", req.Model)}
	}
	if !model.Invocable() {
		return SpeechRequest{}, Model{}, 0, &RequestError{Status: http.StatusConflict, Message: fmt.Sprintf("%s is not available yet", model.Name)}
	}
	req.Input = strings.TrimSpace(req.Input)
	characters := utf8.RuneCountInString(req.Input)
	switch {
	case characters == 0:
		return SpeechRequest{}, Model{}, 0, badRequest("input must be non-empty text")
	case characters > model.MaxInputCharacters:
		return SpeechRequest{}, Model{}, 0, badRequest("input is %d characters; %s accepts at most %d", characters, model.ID, model.MaxInputCharacters)
	case !utf8.ValidString(req.Input):
		return SpeechRequest{}, Model{}, 0, badRequest("input must be UTF-8 text")
	case len(req.Voice) > maxLabel || len(req.Language) > maxLabel:
		return SpeechRequest{}, Model{}, 0, badRequest("voice and language must be short names")
	}
	if req.Voice == "" && len(model.Voices) > 0 {
		req.Voice = model.Voices[0].ID
	}
	if !model.HasVoice(req.Voice) {
		return SpeechRequest{}, Model{}, 0, badRequest("%s has no voice %q", model.ID, req.Voice)
	}
	if req.Language != "" && len(model.Languages) > 0 && !containsFold(model.Languages, req.Language) {
		return SpeechRequest{}, Model{}, 0, badRequest("%s does not support language %q", model.ID, req.Language)
	}
	return req, model, characters, nil
}

func containsFold(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

// ErrUpstream means the engine refused or could not be reached before any audio was sent.
var ErrUpstream = errors.New("modelapi: the model's engine did not answer")

// UpstreamError preserves a pre-audio refusal without exposing the engine's
// response body or internal address. RetryAfter is a bounded delay in seconds.
type UpstreamError struct {
	Status     int
	RetryAfter int
}

func (e *UpstreamError) Error() string { return fmt.Sprintf("modelapi: engine status %d", e.Status) }
func (e *UpstreamError) Unwrap() error { return ErrUpstream }

func retryDelay(raw string) int {
	if seconds, err := strconv.Atoi(raw); err == nil {
		return max(1, min(seconds, 60))
	}
	if when, err := http.ParseTime(raw); err == nil {
		return max(1, min(int(time.Until(when).Seconds())+1, 60))
	}
	return 1
}

// Result describes what reached the client.
type Result struct {
	Delivered bool
	Audio     time.Duration
	Bytes     int64
}

// Proxy streams a request to the model's engine and the audio back, flushing every chunk.
type Proxy struct {
	Client *http.Client
}

// Speech forwards req and copies the response to w. It writes nothing to w and returns
// ErrUpstream when the engine fails before answering 200, so the caller can still refuse cleanly.
func (p Proxy) Speech(ctx context.Context, w http.ResponseWriter, model Model, req SpeechRequest) (Result, error) {
	body, err := json.Marshal(struct {
		Input          string `json:"input"`
		Voice          string `json:"voice,omitempty"`
		Language       string `json:"language,omitempty"`
		Stream         bool   `json:"stream"`
		ResponseFormat string `json:"response_format"`
	}{req.Input, req.Voice, req.Language, true, "wav"})
	if err != nil {
		return Result{}, err
	}
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPost, model.Upstream+speechPath, bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	upstream.Header.Set("Content-Type", "application/json")
	client := p.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(upstream)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return Result{}, &UpstreamError{Status: resp.StatusCode, RetryAfter: retryDelay(resp.Header.Get("Retry-After"))}
	}
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "audio/wav"
	}
	media, _, typeErr := mime.ParseMediaType(contentType)
	if typeErr != nil || (media != "audio/wav" && media != "audio/x-wav") {
		return Result{}, ErrUpstream
	}
	wav, err := readSpeechWAV(resp.Body, model.SampleRateHz)
	if err != nil {
		return Result{}, ErrUpstream
	}
	// A header-only success is not useful audio and must not become a charge.
	var first [2]byte
	if _, err := io.ReadFull(resp.Body, first[:]); err != nil {
		return Result{}, ErrUpstream
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	output := http.NewResponseController(w)
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(stopped); _ = output.SetWriteDeadline(time.Now()) })
	defer func() {
		if !stop() {
			<-stopped
		}
		_ = output.SetWriteDeadline(time.Time{})
	}()
	written, copyErr := copyFlushing(ctx, w, io.MultiReader(bytes.NewReader(wav.prefix), bytes.NewReader(first[:]), resp.Body))
	if copyErr == nil {
		copyErr = ctx.Err()
	}
	samples := max(int64(0), written-int64(len(wav.prefix)))
	result := Result{Bytes: written, Audio: time.Duration(samples / 2 * int64(time.Second) / int64(model.SampleRateHz))}
	if samples%2 != 0 || (wav.sized && samples != wav.dataBytes) {
		copyErr = errSpeechWAVPayload
	}
	if copyErr != nil {
		return result, copyErr
	}
	result.Delivered = true
	return result, nil
}

// copyFlushing copies src to w, flushing after every read so audio reaches the client at once.
func copyFlushing(ctx context.Context, w http.ResponseWriter, src io.Reader) (int64, error) {
	flush := http.NewResponseController(w)
	buf := make([]byte, 16<<10)
	var total int64
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			deadline := time.Now().Add(10 * time.Second)
			if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
				deadline = end
			}
			if err := flush.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return total, err
			}
			if err := ctx.Err(); err != nil {
				return total, err
			}
			if _, err := w.Write(buf[:n]); err != nil {
				return total, err
			}
			total += int64(n)
			if err := flush.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return total, err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return total, nil
		}
		if readErr != nil {
			return total, readErr
		}
	}
}
