// Package loadtest is the S4.4 load, reliability and cost harness (ADR-062). Protocol knowledge
// lives in the workload file's probe; the gateway stays a pure pass-through.
package loadtest

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
)

// Message is one probe message: exactly one of Text or Base64 (binary).
type Message struct {
	Text   string `json:"text,omitempty"`
	Base64 string `json:"base64,omitempty"`
}

func (m Message) payload() (binary bool, data []byte, err error) {
	switch {
	case m.Text != "" && m.Base64 == "":
		return false, []byte(m.Text), nil
	case m.Base64 != "" && m.Text == "":
		data, err = base64.StdEncoding.DecodeString(m.Base64)
		return true, data, err
	}
	return false, nil, errors.New("probe message needs exactly one of text or base64")
}

// FirstMedia says which received frame counts as the model's first media.
type FirstMedia struct {
	BinaryPrefixHex string `json:"binary_prefix_hex,omitempty"`
	TextContains    string `json:"text_contains,omitempty"`
}

// Probe is the protocol-aware part of a workload, expressed as data.
type Probe struct {
	Setup []Message `json:"setup"`
	Media []Message `json:"media"`
	// Request is the one request body an HTTP-streaming session sends (CORE-03f): its
	// payload rides as the request's bytes, text as application/json and binary as
	// application/octet-stream. The streamed answer's chunks are matched like media.
	Request    *Message   `json:"request,omitempty"`
	CadenceMS  int        `json:"cadence_ms"`
	FirstMedia FirstMedia `json:"first_media"`
	// MaxGapMS bounds the silence between received frames after first media (0: unchecked).
	MaxGapMS int `json:"max_gap_ms"`
	// EchoTiming tags the first media send. Use only with an exact echo fixture.
	EchoTiming bool `json:"echo_timing,omitempty"`
	// StreamTiming records an http_stream session's time to first matched chunk from request
	// send, and its server-sent data events per second.
	StreamTiming bool `json:"stream_timing,omitempty"`
	// GlassToGlass makes a WebRTC probe read the burned-in wall-clock stamp
	// (semafore_media::video::stamp) from every decoded frame and report generation-to-display
	// latency on the browser's clock, with counter gaps as lost frames (Plan 40 A2). The app is
	// a Semafore runtime: Setup texts (runtime.hello first) open the control channel, and Media
	// may be empty. Exact only where the browser and the app share a clock.
	GlassToGlass bool `json:"glass_to_glass,omitempty"`
}

// Prices are declared estimate inputs, never billing.
type Prices struct {
	GPUHourUSD          float64 `json:"gpu_hour_usd"`
	ControlPlaneHourUSD float64 `json:"control_plane_hour_usd"`
}

// Workload is one immutable, hashed load run definition.
type Workload struct {
	App                string `json:"app"`
	Organization       string `json:"org,omitempty"`
	Transport          string `json:"transport,omitempty"`
	GatewayURL         string `json:"gateway_url"`
	DirectWebSocketURL string `json:"direct_websocket_url,omitempty"`
	// DirectStreamURL is the http_stream counterpart: the raw container's streaming endpoint.
	DirectStreamURL   string   `json:"direct_stream_url,omitempty"`
	Cluster           string   `json:"cluster"`
	Sessions          int      `json:"sessions"`
	Concurrency       int      `json:"concurrency"`
	ArrivalIntervalMS int      `json:"arrival_interval_ms"`
	SessionSeconds    float64  `json:"session_seconds"`
	DialTimeoutS      int      `json:"dial_timeout_s"`
	MinWarm           int      `json:"min_warm"`
	Probe             Probe    `json:"probe"`
	Prices            Prices   `json:"prices"`
	Profile           *Profile `json:"profile,omitempty"`
	// Arrivals fixes offered work independently of server speed and generator slots.
	// It is mutually exclusive with profile and the legacy interval/length fields.
	Arrivals []Arrival `json:"arrivals,omitempty"`
	// NoEdgeRetry turns off the ADR-095 retry of upgrades refused before any session existed.
	// It is for comparison runs that reproduce the behaviour before that retry.
	NoEdgeRetry bool `json:"no_edge_retry,omitempty"`
	// directArm marks CompareDirectStream's pass: no credential is sent and the answer
	// carries no platform session header.
	directArm bool
	// OnResult, when set, receives each attempt as it finishes, one call at a time, so a
	// caller can keep evidence from a run that never reaches its final report (Plan 31 M0).
	OnResult func(Result) `json:"-"`
}

// Validate refuses incomplete or unbounded workloads.
func (w Workload) Validate() error {
	endpoint, err := url.Parse(w.GatewayURL)
	switch {
	case w.App == "" || err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "":
		return errors.New("workload: app and a valid gateway_url required")
	case w.Transport != "" && w.Transport != "websocket" && w.Transport != "webrtc" && w.Transport != "http_stream":
		return errors.New("workload: transport must be websocket, webrtc or http_stream")
	case w.Transport == "webrtc" && (w.Organization == "" || !browserGatewayOrigin(endpoint)):
		return errors.New("workload: WebRTC requires org and an HTTPS or numeric loopback HTTP gateway origin")
	case w.Transport == "http_stream" && endpoint.Scheme != "http" && endpoint.Scheme != "https":
		return errors.New("workload: http_stream requires an http:// or https:// gateway_url")
	case w.Transport != "webrtc" && w.Transport != "http_stream" && endpoint.Scheme != "ws" && endpoint.Scheme != "wss":
		return errors.New("workload: WebSocket requires a ws:// or wss:// gateway_url")
	case w.Sessions < 1 || w.Sessions > 10000 || w.Concurrency < 1 || w.Concurrency > 1000:
		return errors.New("workload: sessions 1-10000 and concurrency 1-1000 required")
	case (w.SessionSeconds < .001 && w.Arrivals == nil && (w.Profile == nil || w.Profile.Length == nil)) || w.SessionSeconds < 0 ||
		w.SessionSeconds > 24*3600 || math.IsNaN(w.SessionSeconds) || w.DialTimeoutS < 1 || w.DialTimeoutS > 3600 ||
		w.ArrivalIntervalMS < 0 || w.ArrivalIntervalMS > 24*3600*1000:
		return errors.New("workload: positive bounded session_seconds and dial_timeout_s required")
	case w.Transport != "http_stream" && ((len(w.Probe.Media) == 0 && !w.Probe.GlassToGlass) || w.Probe.CadenceMS < 1 || w.Probe.CadenceMS > 24*3600*1000 ||
		w.Probe.MaxGapMS < 0 || w.Probe.MaxGapMS > 24*3600*1000):
		return errors.New("workload: probe media and a positive cadence_ms required")
	case w.Prices.GPUHourUSD < 0 || w.Prices.ControlPlaneHourUSD < 0 || w.MinWarm < 0:
		return errors.New("workload: prices and min_warm must be non-negative")
	}
	if w.Arrivals != nil {
		if err := w.validateArrivals(); err != nil {
			return err
		}
	}
	if w.Profile != nil {
		if err := w.Profile.validate(w); err != nil {
			return err
		}
	}
	if w.DirectWebSocketURL != "" {
		if err := w.validateDirectWebSocket(); err != nil {
			return err
		}
	}
	if w.DirectStreamURL != "" {
		if err := w.validateDirectStream(); err != nil {
			return err
		}
	}
	if w.Probe.StreamTiming && w.Transport != "http_stream" {
		return errors.New("workload: stream_timing is for http_stream probes")
	}
	if w.Probe.GlassToGlass && w.Transport != "webrtc" {
		return errors.New("workload: glass_to_glass is for WebRTC probes")
	}
	if w.Transport == "webrtc" && w.Probe.GlassToGlass {
		if w.Probe.FirstMedia != (FirstMedia{}) || w.Probe.EchoTiming {
			return errors.New("workload: a glass_to_glass probe takes no first_media or echo_timing")
		}
		for _, m := range append(append([]Message{}, w.Probe.Setup...), w.Probe.Media...) {
			if m.Base64 != "" || m.Text == "" {
				return errors.New("workload: glass_to_glass setup and media are text control frames")
			}
		}
		return nil
	}
	if w.Transport == "webrtc" {
		if len(w.Probe.Setup) != 0 || w.Probe.FirstMedia != (FirstMedia{}) || w.Probe.EchoTiming {
			return errors.New("workload: the WebRTC video fixture takes no setup, first_media or echo_timing")
		}
		for _, control := range w.Probe.Media {
			if control.Base64 != "" || (control.Text != "red" && control.Text != "blue") {
				return errors.New("workload: WebRTC fixture controls must be red or blue text")
			}
		}
		return nil
	}
	if w.Transport == "http_stream" {
		// One request per session: reconnect profiles are the WebSocket resident machinery.
		if w.Profile != nil {
			return errors.New("workload: http_stream takes no profile (reconnect plans are WebSocket sessions)")
		}
		if w.Probe.Request == nil || len(w.Probe.Setup) != 0 || len(w.Probe.Media) != 0 || w.Probe.CadenceMS != 0 || w.Probe.EchoTiming {
			return errors.New("workload: an http_stream probe is one request with no setup, media, cadence or echo timing")
		}
		if _, _, err := w.Probe.Request.payload(); err != nil {
			return fmt.Errorf("workload: %w", err)
		}
		if (w.Probe.FirstMedia.BinaryPrefixHex == "") == (w.Probe.FirstMedia.TextContains == "") {
			return errors.New("workload: first_media needs exactly one matcher")
		}
		if _, err := hex.DecodeString(w.Probe.FirstMedia.BinaryPrefixHex); err != nil {
			return fmt.Errorf("workload: binary_prefix_hex: %w", err)
		}
		return nil
	}
	if w.Probe.Request != nil {
		return errors.New("workload: request is for http_stream probes")
	}
	if (w.Probe.FirstMedia.BinaryPrefixHex == "") == (w.Probe.FirstMedia.TextContains == "") {
		return errors.New("workload: first_media needs exactly one matcher")
	}
	if _, err := hex.DecodeString(w.Probe.FirstMedia.BinaryPrefixHex); err != nil {
		return fmt.Errorf("workload: binary_prefix_hex: %w", err)
	}
	for _, m := range append(append([]Message{}, w.Probe.Setup...), w.Probe.Media...) {
		if _, _, err := m.payload(); err != nil {
			return fmt.Errorf("workload: %w", err)
		}
	}
	return nil
}

// Load strictly decodes a workload file and returns it with its SHA-256.
func Load(path string) (Workload, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Workload{}, "", err
	}
	var w Workload
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return Workload{}, "", fmt.Errorf("workload: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Workload{}, "", errors.New("workload: file must contain one object")
	}
	sum := sha256.Sum256(data)
	return w, hex.EncodeToString(sum[:]), w.Validate()
}
