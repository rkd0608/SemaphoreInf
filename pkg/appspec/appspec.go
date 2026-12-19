// Package appspec defines the engine-independent contract for a realtime app.
package appspec

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const maxSpecBytes = 64 * 1024

const ResidentControlPath = "/_semaphore/resident/v1"

// Digest binds an operator's container receipt to the validated, defaulted spec.
func (s Spec) Digest() (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	if s.Artifacts != nil {
		manifest := s.Artifacts.Canonical()
		s.Artifacts = &manifest
	}
	data, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// Health is the HTTP check that marks a replica ready.
type Health struct {
	// Path is the absolute URL path the platform polls on the app's port.
	Path string `json:"path"`
	// StartupTimeoutS is how long a new replica has to pass the check, 1-3600 seconds.
	StartupTimeoutS int `json:"startup_timeout_s"`
}

// Warmup is an optional, synchronous app-owned POST after health succeeds and
// before readiness. TimeoutS cannot exceed the health startup budget.
type Warmup struct {
	// Path is the absolute URL path the platform POSTs to once.
	Path string `json:"path"`
	// TimeoutS is how long warmup may take, from 1 second up to health.startup_timeout_s.
	TimeoutS int `json:"timeout_s"`
}

// MaxGPUsPerReplica is the largest GPU set one replica may ask for: one host's GPUs (Plan 38).
// A host may report more devices than this (agent.MaxGPUs); a replica never spans hosts.
const MaxGPUsPerReplica = 8

// GPU is the accelerator each replica needs.
type GPU struct {
	// Type is the GPU type, required exactly when count is positive.
	Type string `json:"type"`
	// Count is GPUs per replica, 0-8.
	Count int `json:"count"`
}

func (g GPU) Validate() error {
	if g.Count < 0 || g.Count > MaxGPUsPerReplica || (g.Count == 0) != (g.Type == "") ||
		strings.TrimSpace(g.Type) != g.Type || strings.ContainsAny(g.Type, "\x00\r\n") {
		return errors.New("app spec: gpu count must be 0-8 with type required exactly when count is positive")
	}
	return nil
}

// Session limits one session's lifetime.
type Session struct {
	// IdleTimeoutS ends a session with no traffic for this long, 5-3600 seconds.
	IdleTimeoutS int `json:"idle_timeout_s"`
	// MaxDurationS ends a session after this long in total, 60-86400 seconds.
	MaxDurationS int `json:"max_duration_s"`
	// ResidentReconnect lets a client reconnect to the same session on the same replica. It
	// requires recycle restart_after_session and a path separate from the lifecycle path.
	ResidentReconnect bool `json:"resident_reconnect,omitempty"`
	// PlaybackAccounting counts audio playback toward the session; it requires WebSocket
	// resident reconnect.
	PlaybackAccounting bool `json:"playback_accounting,omitempty"`
	// RealtimeAdapter declares that the app speaks the realtime adapter contract of this
	// protocol version (a YYYY-MM-DD date), so it is reachable through /v1/realtime, receives
	// session claims and control messages, and its idle timer counts client frames only.
	// WebSocket or WebRTC apps only. Omit it for every other app.
	RealtimeAdapter string `json:"realtime_adapter,omitempty"`
}

// Scaling bounds the number of replicas.
type Scaling struct {
	// MinWarm is how many replicas stay running with no sessions, 0 up to max_replicas.
	MinWarm int `json:"min_warm"`
	// MaxReplicas is the most replicas the app may run, 1-64.
	MaxReplicas int `json:"max_replicas"`
	// HeadroomPercent keeps this much spare capacity above the sessions held, 0-100: with 20,
	// the scaler runs enough replicas for 1.2 times the held sessions. 0 (the default) keeps
	// none.
	HeadroomPercent int `json:"headroom_percent,omitempty"`
}

type Spec struct {
	// Name is the app's name: 1-63 lowercase letters, digits or internal hyphens.
	Name string `json:"name"`
	// Image is the container image, pinned by digest: a reference ending in @sha256: and 64
	// lowercase hex digits. sema-app deploy pushes the image and writes the digest here.
	Image string `json:"image"`
	// Command is the process to start in the container: a nonempty executable, then its
	// arguments. No NUL bytes.
	Command []string `json:"command"`
	// Port is the container port the app serves on, 1-65535.
	Port int `json:"port"`
	// Path is the URL path sessions connect to: absolute, without traversal, query or fragment.
	Path string `json:"path"`
	// Protocol is how clients talk to the app: websocket, webrtc or http_stream.
	Protocol string `json:"protocol"`
	// Health is the readiness check the platform runs before sending sessions to a replica.
	Health Health `json:"health"`
	// Warmup is an optional POST the platform sends after health succeeds, before the replica
	// is ready.
	Warmup *Warmup `json:"warmup,omitempty"`
	// GPU is the accelerator each replica needs. Omit it, or set count 0, for a CPU app.
	GPU GPU `json:"gpu"`
	// Resources optionally reserves CPU, memory and disk for each replica.
	Resources *Resources `json:"resources,omitempty"`
	// SessionsPerReplica is how many sessions one replica serves at once, 1-256.
	SessionsPerReplica int `json:"sessions_per_replica"`
	// Session sets the idle and total time limits of one session.
	Session Session `json:"session"`
	// Recycle is what happens to a replica after a session: reuse keeps it serving;
	// restart_after_session restarts the container so no state carries to the next session.
	Recycle string `json:"recycle"`
	// Scaling bounds how many replicas run.
	Scaling Scaling `json:"scaling"`
	// Env is extra environment as unique KEY=value entries. Keys that look like credentials
	// (containing TOKEN, SECRET, PASSWORD, API_KEY, APIKEY, CREDENTIAL, PRIVATE_KEY or
	// ACCESS_KEY) are refused: supply those as org secrets at runtime.
	Env []string `json:"env,omitempty"`
	// Artifacts declares the files, such as weights, mounted read-only into each replica.
	Artifacts *ArtifactManifest `json:"artifacts,omitempty"`
	// Probe is optional; specs without it keep their canonical digest.
	Probe *NativeProbe `json:"probe,omitempty"`
	// WebRTC is optional; specs without it keep their canonical digest.
	WebRTC *WebRTC `json:"webrtc,omitempty"`
	// Process is optional; specs without it keep their canonical digest.
	Process *Process `json:"process,omitempty"`
	// Placement is optional; specs without it keep their canonical digest (ADR-104).
	Placement *Placement `json:"placement,omitempty"`
	// Network is the replica's outbound access. Omitted (or "internet"), the app reaches the
	// public internet, never private, metadata or platform addresses. "none" gives it no
	// outbound network at all. Specs without it keep their canonical digest.
	Network string `json:"network,omitempty"`
	// Startup is the optional startup contract (ADR-153): a startup cache, phase reporting,
	// progress-extended readiness and a separate image budget. Specs without it keep their
	// canonical digest.
	Startup *Startup `json:"startup,omitempty"`
}

// Network values an app may declare.
const (
	NetworkInternet = "internet"
	NetworkNone     = "none"
)

// NativeProbe is a customer-declared exchange that proves useful serving, separately from the
// health path. The platform sends Send as one WebSocket message on the app's path and requires
// a reply that starts with Expect. It assigns no meaning to either; both are opaque bytes.
type NativeProbe struct {
	// Send is the message the platform sends, 1-4096 bytes (base64 in JSON).
	Send []byte `json:"send"`
	// Expect is the prefix the reply must start with, 1-4096 bytes (base64 in JSON).
	Expect []byte `json:"expect"`
	// Text sends the probe as a text message instead of a binary one.
	Text bool `json:"text,omitempty"`
	// TimeoutS is how long the platform waits for the reply, 1-60 seconds.
	TimeoutS int `json:"timeout_s"`
}

// MaxNativeProbeBytes bounds each probe message.
const MaxNativeProbeBytes = 4096

func (p NativeProbe) validate(protocol string) error {
	if protocol != "websocket" {
		return errors.New("app spec: probe is supported only for websocket apps")
	}
	if len(p.Send) == 0 || len(p.Send) > MaxNativeProbeBytes || len(p.Expect) == 0 || len(p.Expect) > MaxNativeProbeBytes {
		return fmt.Errorf("app spec: probe send and expect must be 1-%d bytes", MaxNativeProbeBytes)
	}
	if p.Text && (!utf8.Valid(p.Send) || !utf8.Valid(p.Expect)) {
		return errors.New("app spec: text probe messages must be valid UTF-8")
	}
	if p.TimeoutS < 1 || p.TimeoutS > 60 {
		return errors.New("app spec: probe timeout_s must be 1-60")
	}
	return nil
}

var (
	appName  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	imageRef = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]*@sha256:[a-f0-9]{64}$`)
	envName  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// Parse accepts one bounded JSON object. Defaults apply only to omitted fields.
func Parse(data []byte) (Spec, error) {
	var spec Spec
	if len(data) > maxSpecBytes {
		return spec, errors.New("app spec: too large (maximum 64 KiB)")
	}
	// JSON null must not silently preserve defaults or turn required values into zeroes.
	var shape any
	if err := json.Unmarshal(data, &shape); err != nil {
		return spec, fmt.Errorf("app spec: decode: %w", err)
	}
	if _, ok := shape.(map[string]any); !ok {
		return spec, errors.New("app spec: object required")
	}
	if err := rejectNull(shape, "app spec"); err != nil {
		return spec, err
	}
	spec.Path = "/"
	spec.SessionsPerReplica = 1
	// ADR-089: an omitted recycle policy keeps the process warm between sessions.
	spec.Recycle = "reuse"
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&spec); err != nil {
		return Spec{}, fmt.Errorf("app spec: decode: %w", err)
	}
	if err := spec.Validate(); err != nil {
		return Spec{}, err
	}
	return spec, nil
}

func rejectNull(value any, path string) error {
	if value == nil {
		return fmt.Errorf("%s: null is not allowed", path)
	}
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if err := rejectNull(child, path+"."+key); err != nil {
				return err
			}
		}
	case []any:
		for i, child := range v {
			if err := rejectNull(child, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Load limits the read itself, including for files whose size is not known in advance.
func Load(path string) (Spec, error) {
	file, err := os.Open(path)
	if err != nil {
		return Spec{}, fmt.Errorf("app spec: read: %w", err)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxSpecBytes+1))
	if err != nil {
		return Spec{}, fmt.Errorf("app spec: read: %w", err)
	}
	return Parse(data)
}

// Validate also checks specs constructed directly by a caller.
func (s Spec) Validate() error {
	if !ValidName(s.Name) {
		return errors.New("app spec: name must be 1-63 lowercase letters, digits or internal hyphens")
	}
	if !imageRef.MatchString(s.Image) {
		return errors.New("app spec: image must be pinned with @sha256 and 64 lowercase hex digits")
	}
	if len(s.Command) == 0 {
		return errors.New("app spec: command is required")
	}
	for i, arg := range s.Command {
		if strings.ContainsRune(arg, 0) || (i == 0 && strings.TrimSpace(arg) == "") {
			return errors.New("app spec: command requires a nonempty executable and no NUL bytes")
		}
	}
	if s.Port < 1 || s.Port > 65535 {
		return errors.New("app spec: port must be 1-65535")
	}
	if !validPath(s.Path) {
		return errors.New("app spec: path must be an absolute URL path without traversal, query or fragment")
	}
	switch s.Protocol {
	case "websocket", "webrtc", "http_stream":
	default:
		return errors.New("app spec: protocol must be websocket, webrtc or http_stream")
	}
	if !validPath(s.Health.Path) || s.Health.StartupTimeoutS < 1 || s.Health.StartupTimeoutS > 3600 {
		return errors.New("app spec: health requires an absolute path and startup_timeout_s of 1-3600")
	}
	if s.Warmup != nil {
		u, err := url.ParseRequestURI(s.Warmup.Path)
		if err != nil || !validPath(s.Warmup.Path) || u.Path == ResidentControlPath || strings.HasPrefix(u.Path, ResidentControlPath+"/") || s.Warmup.TimeoutS < 1 || s.Warmup.TimeoutS > s.Health.StartupTimeoutS {
			return errors.New("app spec: warmup requires an absolute non-lifecycle path and timeout_s within the health startup budget")
		}
	}
	if err := s.GPU.Validate(); err != nil {
		return err
	}
	if s.Resources != nil {
		if err := s.Resources.Validate(); err != nil {
			return err
		}
	}
	if s.SessionsPerReplica < 1 || s.SessionsPerReplica > 256 {
		return errors.New("app spec: sessions_per_replica must be 1-256")
	}
	if s.Session.IdleTimeoutS < 5 || s.Session.IdleTimeoutS > 3600 || s.Session.MaxDurationS < 60 || s.Session.MaxDurationS > 86400 {
		return errors.New("app spec: session requires idle_timeout_s of 5-3600 and max_duration_s of 60-86400")
	}
	if s.Recycle != "restart_after_session" && s.Recycle != "reuse" {
		return errors.New("app spec: recycle must be restart_after_session or reuse")
	}
	if s.Session.ResidentReconnect && (s.Recycle != "restart_after_session" ||
		s.Path == ResidentControlPath || s.Health.Path == ResidentControlPath) {
		return errors.New("app spec: resident reconnect requires restart_after_session and separate data and lifecycle paths")
	}
	if s.Session.PlaybackAccounting && (!s.Session.ResidentReconnect || s.Protocol != "websocket") {
		return errors.New("app spec: playback accounting requires resident WebSocket reconnect")
	}
	if s.Session.RealtimeAdapter != "" {
		if _, err := time.Parse(time.DateOnly, s.Session.RealtimeAdapter); err != nil || s.Protocol == "http_stream" {
			return errors.New("app spec: session.realtime_adapter must be a YYYY-MM-DD protocol version on a websocket or webrtc app")
		}
	}
	if s.Scaling.MaxReplicas < 1 || s.Scaling.MaxReplicas > 64 || s.Scaling.MinWarm < 0 || s.Scaling.MinWarm > s.Scaling.MaxReplicas {
		return errors.New("app spec: scaling requires 0 <= min_warm <= max_replicas and max_replicas of 1-64")
	}
	if s.Scaling.HeadroomPercent < 0 || s.Scaling.HeadroomPercent > 100 {
		return errors.New("app spec: scaling.headroom_percent must be 0-100")
	}
	seen := make(map[string]bool)
	for _, item := range s.Env {
		key, value, ok := strings.Cut(item, "=")
		if !ok || !envName.MatchString(key) || strings.ContainsRune(value, 0) || seen[key] {
			return errors.New("app spec: env requires unique KEY=value entries without NUL bytes")
		}
		seen[key] = true
		for _, word := range []string{"TOKEN", "SECRET", "PASSWORD", "API_KEY", "APIKEY", "CREDENTIAL", "PRIVATE_KEY", "ACCESS_KEY"} {
			if strings.Contains(strings.ToUpper(key), word) {
				return errors.New("app spec: env credential-like keys must be supplied at runtime")
			}
		}
	}
	if s.Probe != nil {
		if err := s.Probe.validate(s.Protocol); err != nil {
			return err
		}
	}
	if s.Process != nil {
		if err := s.Process.validate(); err != nil {
			return err
		}
	}
	if s.WebRTC != nil {
		if err := s.WebRTC.validate(s.Protocol, s.Env); err != nil {
			return err
		}
	}
	if s.Placement != nil {
		if err := s.Placement.validate(s.GPU); err != nil {
			return err
		}
	}
	switch s.Network {
	case "", NetworkInternet, NetworkNone:
	default:
		return errors.New(`app spec: network must be "internet" or "none"`)
	}
	if s.Startup != nil {
		if err := s.Startup.validate(s.Health); err != nil {
			return err
		}
	}
	if s.Artifacts != nil {
		return s.Artifacts.Validate()
	}
	return nil
}

// ValidName checks the application name used in specs and artifact store paths.
func ValidName(name string) bool { return appName.MatchString(name) }

func validPath(path string) bool {
	u, err := url.ParseRequestURI(path)
	if err != nil || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || u.IsAbs() || u.Host != "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(path, "?#\\\r\n\x00") {
		return false
	}
	if strings.ContainsAny(u.Path, "\\\r\n\x00") {
		return false
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

// Capacity is the number of concurrently admitted sessions on one replica.
func (s Spec) Capacity() int { return s.SessionsPerReplica }

func (s Spec) RestartAfterSession() bool { return s.Recycle == "restart_after_session" }
