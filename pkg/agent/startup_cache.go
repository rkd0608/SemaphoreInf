package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Startup cache restore and capture on the worker (ADR-153 agent item 1). A start looks up
// the cache registered for its key, in its own organization or (for catalog revisions only)
// Semafore's catalog caches; the transport fetches the archive through the weights grant and
// SHA-256 path. The archive is extracted as a writable local copy and bind-mounted at the
// spec's path. With no cache, or any failure on the way, the replica gets an empty directory
// and starts as it would without one: a cache can make a start faster, never stop it.

// Startup cache outcomes, as recorded on the start timeline.
const (
	StartupCacheHit      = "hit"
	StartupCacheMiss     = "miss"
	StartupCacheCaptured = "captured"
)

// StartupCacheRecord is a registered cache, as the directory stores it.
type StartupCacheRecord struct {
	Key            string `json:"key"`
	ArchiveSHA256  string `json:"archive_sha256"`
	ArchiveBytes   int64  `json:"archive_bytes"`
	ContentBytes   int64  `json:"content_bytes"`
	Files          int    `json:"files"`
	ManifestSHA256 string `json:"manifest_sha256"`
	// Catalog marks a Semafore catalog cache: the only kind another organization may read.
	Catalog bool `json:"catalog,omitempty"`
}

func (r StartupCacheRecord) validate() error {
	if !hex64.MatchString(r.Key) || !hex64.MatchString(r.ArchiveSHA256) || !hex64.MatchString(r.ManifestSHA256) ||
		r.ArchiveBytes <= 0 || r.ContentBytes < 0 || r.Files < 0 || r.Files > MaxStartupCacheFiles {
		return errors.New("startup cache: invalid record")
	}
	return nil
}

// StartupCacheSource is the worker's channel to the cache registry and object store. The
// worker never chooses the organization: the directory resolves it from the replica, which
// this agent epoch must own.
type StartupCacheSource interface {
	// Lookup returns the cache registered for key, if any.
	Lookup(ctx context.Context, replica, key string) (StartupCacheRecord, bool, error)
	// Fetch writes the archive to path, verified against the record's size and SHA-256.
	Fetch(ctx context.Context, replica string, rec StartupCacheRecord, path string) error
	// Store uploads the archive at path and registers it under rec.Key.
	Store(ctx context.Context, replica string, rec StartupCacheRecord, path string) error
}

// StartupCaches restores and captures startup caches under Root, an operator-private
// directory on the worker's scratch disk.
type StartupCaches struct {
	Root   string
	Source StartupCacheSource
	Logger *slog.Logger
}

// StartupCacheMount is one replica's cache directory.
type StartupCacheMount struct {
	// Source is the host directory bind-mounted writable at Target.
	Source string
	Target string
	Key    string
	// Outcome is hit or miss at start; captured once a capture was registered.
	Outcome string
	// Reason says why a start that could have hit did not (never secret-bearing).
	Reason string
	// Env is the default library cache variables for the container.
	Env      []string
	replica  string
	limit    int64
	capture  bool
	restored bool
}

var replicaDirName = regexp.MustCompile(`^[a-z0-9-]{1,80}$`)

// Prepare makes the cache directory for one replica and restores the cache for key into it.
// key may be empty when the worker could not key a cache (unknown GPU facts); the replica
// then gets an empty, never-captured directory.
func (c *StartupCaches) Prepare(ctx context.Context, replica string, spec appspec.Spec, key string) (*StartupCacheMount, error) {
	if spec.Startup == nil || spec.Startup.Cache == nil {
		return nil, nil
	}
	if !replicaDirName.MatchString(replica) || c.Root == "" || strings.ContainsAny(c.Root, ",\"\r\n") {
		return nil, errors.New("startup cache: invalid replica directory")
	}
	dir := filepath.Join(c.Root, "replicas", replica)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return nil, fmt.Errorf("startup cache: %w", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return nil, fmt.Errorf("startup cache: clear %w", err)
	}
	if err := os.Mkdir(dir, 0o777); err != nil {
		return nil, fmt.Errorf("startup cache: %w", err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		return nil, fmt.Errorf("startup cache: %w", err)
	}
	cache := spec.Startup.Cache
	m := &StartupCacheMount{Source: dir, Target: cache.MountPath(), Key: key, Outcome: StartupCacheMiss,
		Env: StartupCacheEnv(spec), replica: replica, limit: cache.Limit(), capture: cache.CaptureAfterReady() && key != ""}
	switch {
	case key == "":
		m.Reason = "unkeyed"
	case c.Source == nil:
		m.Reason, m.capture = "no_source", false
	default:
		c.restore(ctx, m)
	}
	return m, nil
}

func (c *StartupCaches) restore(ctx context.Context, m *StartupCacheMount) {
	rec, found, err := c.Source.Lookup(ctx, m.replica, m.Key)
	switch {
	case err != nil:
		m.Reason, m.capture = "lookup_failed", false
		c.log().Warn("startup cache lookup failed", "error", err)
		return
	case !found:
		m.Reason = "absent"
		return
	case rec.Key != m.Key || rec.validate() != nil || rec.ContentBytes > m.limit:
		// A record for another key, or larger than this revision allows, is never read.
		m.Reason, m.capture = "record_refused", false
		return
	}
	// The registered cache exists: a hit never captures again (later growth is a follow-up).
	m.capture = false
	if err := c.fetchAndExtract(ctx, m, rec); err != nil {
		m.Reason = "restore_failed"
		c.log().Warn("startup cache restore failed; starting with an empty cache", "error", err)
		if clear := resetDir(m.Source); clear != nil {
			c.log().Warn("startup cache directory reset failed", "error", clear)
		}
		return
	}
	m.Outcome, m.restored = StartupCacheHit, true
}

func (c *StartupCaches) fetchAndExtract(ctx context.Context, m *StartupCacheMount, rec StartupCacheRecord) error {
	archive := filepath.Join(c.Root, "archives", rec.ArchiveSHA256+".tar.zst")
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		return err
	}
	if err := verifyArchive(archive, rec); err != nil {
		if err := c.Source.Fetch(ctx, m.replica, rec, archive); err != nil {
			return err
		}
		if err := verifyArchive(archive, rec); err != nil {
			_ = os.Remove(archive)
			return err
		}
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	manifest, err := ExtractStartupCache(ctx, file, m.Source, m.limit)
	if err != nil {
		return err
	}
	digest, err := manifest.Digest()
	if err != nil || digest != rec.ManifestSHA256 {
		return ErrStartupCacheCorrupt
	}
	return nil
}

// verifyArchive re-hashes a local archive against its record, so a host-local copy left by
// an earlier replica is reused only when it is exactly the registered one.
func verifyArchive(path string, rec StartupCacheRecord) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, file)
	if err != nil {
		return err
	}
	if n != rec.ArchiveBytes || hex.EncodeToString(h.Sum(nil)) != rec.ArchiveSHA256 {
		return ErrStartupCacheCorrupt
	}
	return nil
}

func resetDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// ShouldCapture reports whether this replica is the first ready start of a key without a
// registered cache.
func (m *StartupCacheMount) ShouldCapture() bool { return m != nil && m.capture && !m.restored }

// Capture archives the replica's cache and registers it. The caller runs it once the replica
// is ready, has passed the gateway probe and has been quiet. A cache over max_bytes, or an
// empty one, is not captured and is not an error.
func (c *StartupCaches) Capture(ctx context.Context, m *StartupCacheMount) (bool, error) {
	if !m.ShouldCapture() || c.Source == nil {
		return false, nil
	}
	m.capture = false // one attempt per replica
	tmp, err := os.CreateTemp(filepath.Join(c.Root, "replicas"), "capture-*.tar.zst")
	if err != nil {
		return false, fmt.Errorf("startup cache: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha256.New()
	counter := &countingWriter{}
	manifest, err := CaptureStartupCache(ctx, m.Source, io.MultiWriter(tmp, h, counter), m.limit)
	closeErr := tmp.Close()
	if errors.Is(err, ErrStartupCacheTooLarge) {
		m.Reason = "too_large"
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if closeErr != nil {
		return false, closeErr
	}
	if len(manifest.Files) == 0 {
		m.Reason = "empty"
		return false, nil
	}
	digest, err := manifest.Digest()
	if err != nil {
		return false, err
	}
	rec := StartupCacheRecord{Key: m.Key, ArchiveSHA256: hex.EncodeToString(h.Sum(nil)), ArchiveBytes: counter.n,
		ContentBytes: manifest.ContentBytes, Files: len(manifest.Files), ManifestSHA256: digest}
	if err := c.Source.Store(ctx, m.replica, rec, tmp.Name()); err != nil {
		return false, err
	}
	m.Outcome = StartupCacheCaptured
	return true, nil
}

// Release removes the replica's cache directory.
func (c *StartupCaches) Release(m *StartupCacheMount) error {
	if m == nil {
		return nil
	}
	return os.RemoveAll(m.Source)
}

func (c *StartupCaches) log() *slog.Logger {
	if c.Logger != nil {
		return c.Logger
	}
	return slog.Default()
}

type countingWriter struct{ n int64 }

func (w *countingWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}
