package snapshot

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Engine control-route authentication (semafore-engines track A contract §3a). An engine's
// control routes (/sleep, /wake, /snapshot/*, /startup) need `Authorization: Bearer <token>`;
// the token comes from SEMAPHORE_CONTROL_TOKEN in the container's environment, set by the
// agent per replica. A restore rotates it through the NVIDIA Snapshot `refresh-environment`
// file: /snapshot/resume is authorised with the token the snapshotted process holds, and the
// engine switches to the new one while applying the file, before it wakes.
const (
	ControlTokenEnv = "SEMAPHORE_CONTROL_TOKEN"
	// MinControlTokenChars is the engine's floor; NewControlToken gives 43.
	MinControlTokenChars = 16
	maxControlTokenChars = 4096
	controlTokenBytes    = 32
	// RefreshEnvironmentFile is the file in SNAPSHOT_CONTROL_DIR an engine applies to its
	// environment on restore: NUL-separated KEY=VALUE entries.
	RefreshEnvironmentFile = "refresh-environment"
	// controlTokenFile holds the snapshotted process's token beside the snapshot, mode 0600.
	// It is not listed in the manifest (hashTree skips it). The CRIU image already holds the
	// token in the process's memory, so keeping it here exposes nothing the snapshot did not.
	controlTokenFile = "control-token"
	redacted         = "[redacted]"
)

// ReasonControlToken is recorded when a restore cannot rotate the engine's control token.
const ReasonControlToken = "control_token_unavailable"

// ControlToken is a replica's engine control token. It prints and marshals as "[redacted]",
// so a logged request, result or manifest never carries it; Reveal returns the value.
type ControlToken string

// NewControlToken returns a fresh token: 32 bytes from crypto/rand, base64url (43 chars).
func NewControlToken() (ControlToken, error) {
	b := make([]byte, controlTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("snapshot: generate control token: %w", err)
	}
	return ControlToken(base64.RawURLEncoding.EncodeToString(b)), nil
}

// Reveal returns the token's value, for the Authorization header and the environment.
func (t ControlToken) Reveal() string { return string(t) }

// String implements fmt.Stringer without the value.
func (t ControlToken) String() string {
	if t == "" {
		return ""
	}
	return redacted
}

// GoString implements fmt.GoStringer without the value.
func (t ControlToken) GoString() string { return fmt.Sprintf("%q", t.String()) }

// MarshalText keeps the value out of JSON and text encodings.
func (t ControlToken) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

// EnvEntry is the container environment entry that carries the token.
func (t ControlToken) EnvEntry() string { return ControlTokenEnv + "=" + string(t) }

// Validate refuses a token the engine would reject or that could not travel in a header and a
// NUL-separated environment file.
func (t ControlToken) Validate() error {
	if len(t) < MinControlTokenChars || len(t) > maxControlTokenChars {
		return fmt.Errorf("snapshot: control token must be %d to %d characters", MinControlTokenChars, maxControlTokenChars)
	}
	for _, c := range []byte(t) {
		if c <= ' ' || c >= 0x7f {
			return errors.New("snapshot: control token must be printable ASCII without spaces")
		}
	}
	return nil
}

// writeRefreshEnvironment puts the new token in dir/refresh-environment for the engine to
// apply on resume. The file is written to a temporary name and renamed, mode 0600, owned by
// the control directory's owner (the engine's user), so only the engine and root read it.
func writeRefreshEnvironment(dir string, token ControlToken) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("snapshot: control directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("snapshot: control directory %q is not a directory", dir)
	}
	tmp, err := os.CreateTemp(dir, "."+RefreshEnvironmentFile+"-")
	if err != nil {
		return fmt.Errorf("snapshot: create refresh-environment: %w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("snapshot: refresh-environment mode: %w", err)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if err := tmp.Chown(int(st.Uid), int(st.Gid)); err != nil {
			tmp.Close()
			return fmt.Errorf("snapshot: refresh-environment owner: %w", err)
		}
	}
	if _, err := tmp.Write([]byte(token.EnvEntry() + "\x00")); err != nil {
		tmp.Close()
		return fmt.Errorf("snapshot: write refresh-environment: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("snapshot: write refresh-environment: %w", err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, RefreshEnvironmentFile)); err != nil {
		return fmt.Errorf("snapshot: place refresh-environment: %w", err)
	}
	return nil
}

func removeRefreshEnvironment(dir string) {
	if dir != "" {
		_ = os.Remove(filepath.Join(dir, RefreshEnvironmentFile))
	}
}

// writeControlToken stores the snapshotted process's token in a snapshot directory.
func writeControlToken(dir string, token ControlToken) error {
	if err := os.WriteFile(filepath.Join(dir, controlTokenFile), []byte(token), 0o600); err != nil {
		return fmt.Errorf("snapshot: store control token: %w", err)
	}
	return nil
}

// readControlToken reads it back for a restore.
func readControlToken(dir string) (ControlToken, error) {
	data, err := os.ReadFile(filepath.Join(dir, controlTokenFile))
	if err != nil {
		return "", fmt.Errorf("snapshot: read control token: %w", err)
	}
	t := ControlToken(data)
	if err := t.Validate(); err != nil {
		return "", err
	}
	return t, nil
}

// ControlTokenHook is an EngineHook that can present a replica's control token.
type ControlTokenHook interface {
	EngineHook
	WithControlToken(ControlToken) EngineHook
}

// ControlTokenVerifier is a hook that can confirm the engine accepts its token.
type ControlTokenVerifier interface {
	VerifyControlToken(ctx context.Context) error
}

// hookFor binds the hook to a replica's token when it can take one.
func (s *Snapshotter) hookFor(token ControlToken) EngineHook {
	h := s.hook()
	if th, ok := h.(ControlTokenHook); ok && token != "" {
		return th.WithControlToken(token)
	}
	return h
}
