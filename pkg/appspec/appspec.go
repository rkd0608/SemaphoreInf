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

type Health struct {
	Path            string `json:"path"`
	StartupTimeoutS int    `json:"startup_timeout_s"`
}

// Warmup is an optional, synchronous app-owned POST after health succeeds and
// before readiness. TimeoutS cannot exceed the health startup budget.
type Warmup struct {
	Path     string `json:"path"`
	TimeoutS int    `json:"timeout_s"`
}

type GPU struct {
	Type  string `json:"type"`
	Count int    `json:"count"`
}

func (g GPU) Validate() error {
	if g.Count < 0 || g.Count > 8 || (g.Count == 0) != (g.Type == "") ||
		strings.TrimSpace(g.Type) != g.Type || strings.ContainsAny(g.Type, "\x00\r\n") {
		return errors.New("app spec: gpu count must be 0-8 with type required exactly when count is positive")
	}
	return nil
}

type Session struct {
	IdleTimeoutS       int  `json:"idle_timeout_s"`
	MaxDurationS       int  `json:"max_duration_s"`
	ResidentReconnect  bool `json:"resident_reconnect,omitempty"`
	PlaybackAccounting bool `json:"playback_accounting,omitempty"`
}

type Scaling struct {
	MinWarm     int `json:"min_warm"`
	MaxReplicas int `json:"max_replicas"`
}

type Spec struct {
	Name               string            `json:"name"`
	Image              string            `json:"image"`
	Command            []string          `json:"command"`
	Port               int               `json:"port"`
	Path               string            `json:"path"`
	Protocol           string            `json:"protocol"`
	Health             Health            `json:"health"`
	Warmup             *Warmup           `json:"warmup,omitempty"`
	GPU                GPU               `json:"gpu"`
	Resources          *Resources        `json:"resources,omitempty"`
	SessionsPerReplica int               `json:"sessions_per_replica"`
	Session            Session           `json:"session"`
	Recycle            string            `json:"recycle"`
	Scaling            Scaling           `json:"scaling"`
	Env                []string          `json:"env,omitempty"`
	Artifacts          *ArtifactManifest `json:"artifacts,omitempty"`
	// Probe is optional; specs without it keep their canonical digest.
	Probe *NativeProbe `json:"probe,omitempty"`
	// WebRTC is optional; specs without it keep their canonical digest.
	WebRTC *WebRTC `json:"webrtc,omitempty"`
	// Process is optional; specs without it keep their canonical digest.
	Process *Process `json:"process,omitempty"`
	// Placement is optional; specs without it keep their canonical digest (ADR-104).
	Placement *Placement `json:"placement,omitempty"`
}

// NativeProbe is a customer-declared exchange that proves useful serving, separately from the
// health path. The platform sends Send as one WebSocket message on the app's path and requires
// a reply that starts with Expect. It assigns no meaning to either; both are opaque bytes.
type NativeProbe struct {
	Send     []byte `json:"send"`
	Expect   []byte `json:"expect"`
	Text     bool   `json:"text,omitempty"`
	TimeoutS int    `json:"timeout_s"`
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
	if s.Scaling.MaxReplicas < 1 || s.Scaling.MaxReplicas > 64 || s.Scaling.MinWarm < 0 || s.Scaling.MinWarm > s.Scaling.MaxReplicas {
		return errors.New("app spec: scaling requires 0 <= min_warm <= max_replicas and max_replicas of 1-64")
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
