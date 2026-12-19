// Package hostcache is the worker host's file cache on its scratch disk (ADR-153 agent item 3,
// track C2 groundwork): one least-recently-used store for container images, weights, startup
// caches and GPU snapshots, so a warm host keeps what the next start needs and evicts what it
// does not.
//
// Directory entries live under <root>/<kind>/<key>/ with a metadata file beside their content.
// A new entry is written into a staging directory and renamed into place on Commit, so a crash
// never leaves a half entry under a key; Open removes leftover staging directories. Entries
// held by a running replica are pinned and never evicted. External entries (container images
// that Docker stores itself) are recorded with their size and evicted through a callback.
//
// Off unless SEMAFORE_HOST_CACHE=1; nothing in the agent uses it yet.
package hostcache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// FlagEnv turns the host cache on.
const FlagEnv = "SEMAFORE_HOST_CACHE"

// EnabledFromEnv reports whether the flag is set.
func EnabledFromEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(FlagEnv)))
	return v == "1" || v == "true"
}

// Kind is what an entry holds.
type Kind string

const (
	KindImage        Kind = "image"         // external: Docker keeps the layers
	KindWeights      Kind = "weights"       // a revision's verified weight bundle
	KindStartupCache Kind = "startup_cache" // a startup cache archive or its unpacked copy
	KindSnapshot     Kind = "snapshot"      // a GPU snapshot directory (package snapshot's store)
)

var kinds = []Kind{KindImage, KindWeights, KindStartupCache, KindSnapshot}

const (
	metaFile      = ".hostcache.json"
	stagingPrefix = ".staging-"
	touchEvery    = time.Minute
)

var keyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

// Errors.
var (
	ErrInvalid  = errors.New("hostcache: invalid kind or key")
	ErrNoSpace  = errors.New("hostcache: not enough unpinned space to fit the entry")
	ErrExists   = errors.New("hostcache: entry already present")
	ErrNotFound = errors.New("hostcache: entry not found")
	ErrPinned   = errors.New("hostcache: entry is in use")
)

// Entry is one cached item.
type Entry struct {
	Kind     Kind      `json:"kind"`
	Key      string    `json:"key"`
	Bytes    int64     `json:"bytes"`
	LastUsed time.Time `json:"last_used"`
	External bool      `json:"external,omitempty"`
	pins     int
	touched  time.Time
	evicting bool // chosen as a victim; its files are being removed outside the lock
}

// Config sets a cache.
type Config struct {
	Root     string
	MaxBytes int64 // the cache's share of the scratch disk
	// MinFreeBytes keeps this much of the filesystem free whatever MaxBytes allows.
	MinFreeBytes int64
	// FreeBytes reads the filesystem's free space (statfs on Linux); nil skips the check.
	FreeBytes func(path string) (int64, error)
	// EvictExternal removes an external entry (docker image rm by digest).
	EvictExternal func(ctx context.Context, e Entry) error
	Now           func() time.Time
}

// Cache is safe for concurrent use.
type Cache struct {
	cfg     Config
	mu      sync.Mutex
	entries map[string]*Entry
	used    int64 // committed and recorded entries
	pending int64 // open reservations, not yet committed or aborted
}

func id(kind Kind, key string) string { return string(kind) + "/" + key }

func validate(kind Kind, key string) error {
	if !slices.Contains(kinds, kind) || !keyRE.MatchString(key) {
		return fmt.Errorf("%w: %q/%q", ErrInvalid, kind, key)
	}
	return nil
}

// Open loads the index from disk, dropping staging leftovers and entries without metadata.
func Open(cfg Config) (*Cache, error) {
	if cfg.Root == "" || !filepath.IsAbs(cfg.Root) || cfg.MaxBytes <= 0 {
		return nil, errors.New("hostcache: an absolute root and a positive size are required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	c := &Cache{cfg: cfg, entries: map[string]*Entry{}}
	for _, k := range kinds {
		dir := filepath.Join(cfg.Root, string(k))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("hostcache: create %s: %w", dir, err)
		}
		items, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("hostcache: read %s: %w", dir, err)
		}
		for _, it := range items {
			p := filepath.Join(dir, it.Name())
			if strings.HasPrefix(it.Name(), stagingPrefix) || !keyRE.MatchString(it.Name()) {
				_ = os.RemoveAll(p)
				continue
			}
			e, err := readMeta(p)
			if err != nil || e.Kind != k || e.Key != it.Name() {
				_ = os.RemoveAll(p) // unreadable metadata: the content cannot be trusted
				continue
			}
			c.entries[id(k, e.Key)] = e
			c.used += e.Bytes
		}
	}
	return c, nil
}

func readMeta(dir string) (*Entry, error) {
	data, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err != nil {
		return nil, err
	}
	var e Entry
	if err := json.Unmarshal(data, &e); err != nil {
		return nil, err
	}
	if e.Bytes < 0 {
		return nil, errors.New("negative size")
	}
	return &e, nil
}

func (c *Cache) dir(kind Kind, key string) string {
	return filepath.Join(c.cfg.Root, string(kind), key)
}

func (c *Cache) writeMeta(e *Entry) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	tmp := filepath.Join(c.dir(e.Kind, e.Key), metaFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(c.dir(e.Kind, e.Key), metaFile))
}

// Staging is an entry being written.
type Staging struct {
	c        *Cache
	kind     Kind
	key      string
	Dir      string
	reserved int64
	written  atomic.Int64 // bytes written through Create
	done     bool
}

// Reserve makes room for bytes (evicting least-recently-used unpinned entries only when that
// is enough) and returns a staging directory to write the entry into. The reservation counts
// against the cache and the filesystem's free space until Commit or Abort.
func (c *Cache) Reserve(ctx context.Context, kind Kind, key string, bytes int64) (*Staging, error) {
	if err := validate(kind, key); err != nil {
		return nil, err
	}
	if kind == KindImage {
		return nil, fmt.Errorf("%w: images are external; use Record", ErrInvalid)
	}
	if bytes <= 0 {
		return nil, fmt.Errorf("%w: size must be positive", ErrInvalid)
	}
	if err := c.claim(ctx, kind, key, bytes); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(filepath.Join(c.cfg.Root, string(kind)), stagingPrefix)
	if err != nil {
		c.release(bytes)
		return nil, fmt.Errorf("hostcache: create staging: %w", err)
	}
	return &Staging{c: c, kind: kind, key: key, Dir: dir, reserved: bytes}, nil
}

// Create opens a new file in the staging directory (name is relative and stays inside it)
// whose writes, together with every other file opened through Create, cannot exceed the
// reservation: a write past it fails with ErrNoSpace. Writers should use it rather than
// writing into Dir directly, so a runaway writer cannot fill the disk before Commit measures.
func (s *Staging) Create(name string) (io.WriteCloser, error) {
	if s.done {
		return nil, errors.New("hostcache: staging already finished")
	}
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return nil, fmt.Errorf("hostcache: open staging: %w", err)
	}
	defer root.Close()
	if dir := filepath.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("hostcache: create %s: %w", dir, err)
		}
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("hostcache: create %s: %w", name, err)
	}
	return &boundedFile{f: f, s: s}, nil
}

type boundedFile struct {
	f *os.File
	s *Staging
}

func (b *boundedFile) Write(p []byte) (int, error) {
	if b.s.written.Add(int64(len(p))) > b.s.reserved {
		b.s.written.Add(-int64(len(p)))
		return 0, fmt.Errorf("%w: write exceeds the %d-byte reservation", ErrNoSpace, b.s.reserved)
	}
	n, err := b.f.Write(p)
	if n < len(p) {
		b.s.written.Add(-int64(len(p) - n))
	}
	return n, err
}

func (b *boundedFile) Close() error { return b.f.Close() }

// Commit measures what was written, refuses an entry larger than its reservation, and moves
// it under its key.
func (s *Staging) Commit() (Entry, error) {
	if s.done {
		return Entry{}, errors.New("hostcache: staging already finished")
	}
	size, err := treeBytes(s.Dir)
	if err != nil {
		s.Abort()
		return Entry{}, err
	}
	if size > s.reserved {
		s.Abort()
		return Entry{}, fmt.Errorf("hostcache: wrote %d bytes into a %d-byte reservation", size, s.reserved)
	}
	c := s.c
	c.mu.Lock()
	defer c.mu.Unlock()
	s.done = true
	c.pending -= s.reserved
	if _, ok := c.entries[id(s.kind, s.key)]; ok {
		_ = os.RemoveAll(s.Dir)
		return Entry{}, ErrExists
	}
	final := c.dir(s.kind, s.key)
	if err := os.Rename(s.Dir, final); err != nil {
		_ = os.RemoveAll(s.Dir)
		return Entry{}, fmt.Errorf("hostcache: commit: %w", err)
	}
	now := c.cfg.Now()
	e := &Entry{Kind: s.kind, Key: s.key, Bytes: size, LastUsed: now, touched: now}
	if err := c.writeMeta(e); err != nil {
		_ = os.RemoveAll(final)
		return Entry{}, fmt.Errorf("hostcache: write metadata: %w", err)
	}
	c.entries[id(s.kind, s.key)] = e
	c.used += size
	return *e, nil
}

// Abort drops the staging directory and its reservation.
func (s *Staging) Abort() {
	if s.done {
		return
	}
	s.done = true
	_ = os.RemoveAll(s.Dir)
	s.c.release(s.reserved)
}

// Record adds an external entry (a pulled image) after making room for it. Its metadata lives
// in a directory of its own so Open finds it again.
func (c *Cache) Record(ctx context.Context, kind Kind, key string, bytes int64) (Entry, error) {
	if err := validate(kind, key); err != nil {
		return Entry{}, err
	}
	if kind != KindImage || bytes <= 0 {
		return Entry{}, fmt.Errorf("%w: only images are external, with a positive size", ErrInvalid)
	}
	c.mu.Lock()
	if e, ok := c.entries[id(kind, key)]; ok && !e.evicting {
		c.mu.Unlock()
		return *e, nil
	}
	c.mu.Unlock()
	if err := c.claim(ctx, kind, key, bytes); err != nil {
		return Entry{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending -= bytes
	if e, ok := c.entries[id(kind, key)]; ok && !e.evicting {
		return *e, nil // recorded concurrently
	}
	if err := os.MkdirAll(c.dir(kind, key), 0o700); err != nil {
		return Entry{}, fmt.Errorf("hostcache: record %s: %w", key, err)
	}
	now := c.cfg.Now()
	e := &Entry{Kind: kind, Key: key, Bytes: bytes, LastUsed: now, External: true, touched: now}
	if err := c.writeMeta(e); err != nil {
		return Entry{}, err
	}
	c.entries[id(kind, key)] = e
	c.used += bytes
	return *e, nil
}

// Acquire pins an entry for a replica and marks it used. The returned release unpins it; it is
// safe to call more than once. The path is empty for external entries.
func (c *Cache) Acquire(kind Kind, key string) (path string, release func(), err error) {
	if err := validate(kind, key); err != nil {
		return "", nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id(kind, key)]
	if !ok || e.evicting {
		return "", nil, ErrNotFound
	}
	e.pins++
	now := c.cfg.Now()
	e.LastUsed = now
	if now.Sub(e.touched) >= touchEvery {
		e.touched = now
		_ = c.writeMeta(e) // best effort: a lost touch only makes the entry look older
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if e.pins > 0 {
				e.pins--
			}
		})
	}
	if !e.External {
		path = c.dir(kind, key)
	}
	return path, release, nil
}

// Remove deletes an unpinned entry.
func (c *Cache) Remove(ctx context.Context, kind Kind, key string) error {
	if err := validate(kind, key); err != nil {
		return err
	}
	c.mu.Lock()
	e, ok := c.entries[id(kind, key)]
	switch {
	case !ok || e.evicting:
		c.mu.Unlock()
		return ErrNotFound
	case e.pins > 0:
		c.mu.Unlock()
		return ErrPinned
	case e.External && c.cfg.EvictExternal == nil:
		c.mu.Unlock()
		return errors.New("hostcache: no external evictor configured")
	}
	e.evicting = true
	c.mu.Unlock()
	return c.evict(ctx, []*Entry{e})
}

// claim reserves need bytes. Under the lock it plans the eviction, refusing with ErrNoSpace
// (and evicting nothing) when even every evictable entry would not make room or the free
// space cannot be read; it then records the claim as pending and evicts the planned victims
// outside the lock. A failed eviction gives the claim back.
func (c *Cache) claim(ctx context.Context, kind Kind, key string, need int64) error {
	c.mu.Lock()
	if e, ok := c.entries[id(kind, key)]; ok && !e.evicting && kind != KindImage {
		c.mu.Unlock()
		return ErrExists
	}
	victims, err := c.planLocked(need)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	for _, v := range victims {
		v.evicting = true
	}
	c.pending += need
	c.mu.Unlock()
	if err := c.evict(ctx, victims); err != nil {
		c.release(need)
		return err
	}
	return nil
}

func (c *Cache) release(bytes int64) {
	c.mu.Lock()
	c.pending -= bytes
	c.mu.Unlock()
}

// planLocked returns the least-recently-used victims whose eviction makes need fit both the
// cache's size and the filesystem's free-space floor, or ErrNoSpace if nothing would. Open
// reservations count as used against both: their bytes are not on disk yet, so the
// filesystem's free space still includes them.
func (c *Cache) planLocked(need int64) ([]*Entry, error) {
	if need > c.cfg.MaxBytes {
		return nil, fmt.Errorf("%w: %d bytes exceeds the cache size %d", ErrNoSpace, need, c.cfg.MaxBytes)
	}
	checkFree := c.cfg.FreeBytes != nil && c.cfg.MinFreeBytes > 0
	var free int64
	if checkFree {
		f, err := c.cfg.FreeBytes(c.cfg.Root)
		if err != nil {
			return nil, fmt.Errorf("%w: read free space: %v", ErrNoSpace, err)
		}
		free = f
	}
	fits := func(freed int64) bool {
		if c.used+c.pending-freed+need > c.cfg.MaxBytes {
			return false
		}
		return !checkFree || free+freed-c.pending-need >= c.cfg.MinFreeBytes
	}
	if fits(0) {
		return nil, nil
	}
	var candidates []*Entry
	for _, e := range c.entries {
		if e.pins > 0 || e.evicting || (e.External && c.cfg.EvictExternal == nil) {
			continue
		}
		candidates = append(candidates, e)
	}
	slices.SortFunc(candidates, func(a, b *Entry) int {
		if d := a.LastUsed.Compare(b.LastUsed); d != 0 {
			return d
		}
		return strings.Compare(id(a.Kind, a.Key), id(b.Kind, b.Key))
	})
	var freed int64
	for i, e := range candidates {
		freed += e.Bytes
		if fits(freed) {
			return candidates[:i+1], nil
		}
	}
	return nil, ErrNoSpace
}

// evict removes victims already marked evicting, outside the lock, and drops each from the
// index once its files are gone. On a failure the remaining victims are kept.
func (c *Cache) evict(ctx context.Context, victims []*Entry) error {
	for i, e := range victims {
		err := c.evictFiles(ctx, e)
		c.mu.Lock()
		if err != nil {
			for _, rest := range victims[i:] {
				rest.evicting = false
			}
			c.mu.Unlock()
			return fmt.Errorf("hostcache: evict %s/%s: %w", e.Kind, e.Key, err)
		}
		delete(c.entries, id(e.Kind, e.Key))
		c.used -= e.Bytes
		c.mu.Unlock()
	}
	return nil
}

func (c *Cache) evictFiles(ctx context.Context, e *Entry) error {
	if e.External {
		if err := c.cfg.EvictExternal(ctx, *e); err != nil {
			return err
		}
	}
	return os.RemoveAll(c.dir(e.Kind, e.Key))
}

// Holdings lists the keys of one kind the host holds: what the controller's warm placement
// asks about (appdir.WarmHoldings).
func (c *Cache) Holdings(kind Kind) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, e := range c.entries {
		if e.Kind == kind && !e.evicting {
			out = append(out, e.Key)
		}
	}
	slices.Sort(out)
	return out
}

// Stats is the cache's occupancy.
type Stats struct {
	UsedBytes int64 `json:"used_bytes"`
	MaxBytes  int64 `json:"max_bytes"`
	Entries   int   `json:"entries"`
	Pinned    int   `json:"pinned"`
}

// Stats reports occupancy, counting open reservations as used.
func (c *Cache) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Stats{UsedBytes: c.used + c.pending, MaxBytes: c.cfg.MaxBytes, Entries: len(c.entries)}
	for _, e := range c.entries {
		if e.pins > 0 {
			s.Pinned++
		}
	}
	return s
}

func treeBytes(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("hostcache: measure staging: %w", err)
	}
	return total, nil
}
