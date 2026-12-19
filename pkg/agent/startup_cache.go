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
	"time"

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

// StartupCacheSource is one replica's channel to the cache registry and object store. It is
// bound to the replica's directory ID and agent epoch, so the worker never chooses the
// organization: the directory resolves it from the replica that epoch owns.
type StartupCacheSource interface {
	// Lookup returns the cache registered for key, if any.
	Lookup(ctx context.Context, key string) (StartupCacheRecord, bool, error)
	// Fetch writes the archive to path, verified against the record's size and SHA-256.
	Fetch(ctx context.Context, rec StartupCacheRecord, path string) error
	// Store uploads the archive at path and registers it under rec.Key. replaces is the archive
	// SHA-256 of a registered cache this capture may replace (one that failed to restore), or
	// "" to register only a new key. It reports whether this capture became the registered
	// cache: false when another replica registered the key first.
	Store(ctx context.Context, rec StartupCacheRecord, replaces, path string) (bool, error)
}

// Host-local archive retention: an archive a later replica on the same host may reuse is
// kept this long after its last use; an interrupted fetch's temporary file, this long.
const (
	startupArchiveRetention = 24 * time.Hour
	startupFetchRetention   = time.Hour
	startupArchiveSuffix    = ".tar.zst"
	startupFetchPattern     = "fetch-*.part"
)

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
	limit    int64
	capture  bool
	restored bool
	// replaces is the archive SHA-256 of the registered cache that failed to restore, which a
	// capture of this replica may replace.
	replaces string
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
		Env: StartupCacheEnv(spec), limit: cache.Limit(), capture: cache.CaptureAfterReady() && key != ""}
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
	rec, found, err := c.Source.Lookup(ctx, m.Key)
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
	capture := m.capture
	m.capture = false
	if err := c.fetchAndExtract(ctx, m, rec); err != nil {
		m.Reason = "restore_failed"
		c.log().Warn("startup cache restore failed; starting with an empty cache", "error", err)
		if clear := resetDir(m.Source); clear != nil {
			c.log().Warn("startup cache directory reset failed", "error", clear)
			return
		}
		// A cache that cannot be restored would otherwise miss on every start: this replica
		// may capture a replacement, registered only while the broken archive is still the one
		// registered (the directory checks replaces).
		if ctx.Err() == nil {
			m.capture, m.replaces = capture, rec.ArchiveSHA256
		}
		return
	}
	m.Outcome, m.restored = StartupCacheHit, true
}

// fetchAndExtract restores rec into the replica's directory. A host-local archive is reused
// when it hashes to the record; otherwise the archive is fetched into a file of this replica's
// own, so replicas restoring the same archive at once never write one file. Extraction reads
// from the open file, and only an archive that extracted to the registered manifest is
// published for reuse, by an atomic rename.
func (c *StartupCaches) fetchAndExtract(ctx context.Context, m *StartupCacheMount, rec StartupCacheRecord) error {
	dir := filepath.Join(c.Root, "archives")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	archive := filepath.Join(dir, rec.ArchiveSHA256+startupArchiveSuffix)
	file, reused, err := c.openArchive(ctx, dir, archive, rec)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if !reused {
		defer func() { _ = os.Remove(file.Name()) }() // no-op once renamed into place
	}
	manifest, err := ExtractStartupCache(ctx, file, m.Source, m.limit)
	if err != nil {
		return err
	}
	digest, err := manifest.Digest()
	if err != nil || digest != rec.ManifestSHA256 {
		return ErrStartupCacheCorrupt
	}
	now := time.Now()
	if reused {
		_ = os.Chtimes(archive, now, now) // keeps it inside the retention window
	} else if err := os.Rename(file.Name(), archive); err != nil {
		c.log().Warn("startup cache archive not kept for reuse", "error", err)
	}
	c.pruneArchives(dir, archive, now)
	return nil
}

// openArchive returns the host-local archive positioned at its start when it hashes to rec,
// else a fresh fetch in a temporary file. The transport verifies a fetch's size and SHA-256
// (FetchObjectFile), so a fetched archive is not hashed again here; extraction still checks
// every file and the manifest.
func (c *StartupCaches) openArchive(ctx context.Context, dir, archive string, rec StartupCacheRecord) (*os.File, bool, error) {
	if file, err := os.Open(archive); err == nil {
		if verifyArchive(file, rec) == nil {
			if _, err := file.Seek(0, io.SeekStart); err == nil {
				return file, true, nil
			}
		}
		_ = file.Close()
	}
	tmp, err := os.CreateTemp(dir, startupFetchPattern)
	if err != nil {
		return nil, false, err
	}
	name := tmp.Name()
	_ = tmp.Close()
	if err := c.Source.Fetch(ctx, rec, name); err != nil {
		_ = os.Remove(name)
		return nil, false, err
	}
	file, err := os.Open(name)
	if err != nil {
		_ = os.Remove(name)
		return nil, false, err
	}
	return file, false, nil
}

// verifyArchive hashes an open local archive against its record, so a host-local copy left by
// an earlier replica is reused only when it is exactly the registered one.
func verifyArchive(file *os.File, rec StartupCacheRecord) error {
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

// pruneArchives removes host-local archives unused for startupArchiveRetention and fetch
// files abandoned for startupFetchRetention, keeping the archive just used. A replica still
// extracting from a removed file keeps reading its open descriptor.
func (c *StartupCaches) pruneArchives(dir, keep string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		info, err := e.Info()
		if path == keep || err != nil || !info.Mode().IsRegular() {
			continue
		}
		age := now.Sub(info.ModTime())
		fetch, _ := filepath.Match(startupFetchPattern, e.Name())
		if (fetch && age > startupFetchRetention) || (strings.HasSuffix(e.Name(), startupArchiveSuffix) && age > startupArchiveRetention) {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				c.log().Warn("startup cache archive prune failed", "error", err)
			}
		}
	}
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
	registered, err := c.Source.Store(ctx, rec, m.replaces, tmp.Name())
	if err != nil {
		return false, err
	}
	if !registered {
		// Another replica of the same key registered first; its cache is the one served.
		m.Reason = "already_registered"
		return false, nil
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
