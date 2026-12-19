package appspec

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The startup contract v1 (ADR-153, report §6.2). Everything here is optional: a spec without
// a startup block starts exactly as before, with one health budget and no cache. Defaults are
// read through accessors so that the stored spec, and its digest, stay as the user wrote it.

const (
	// DefaultStartupCachePath is where the startup cache appears in the container unless the
	// spec names another path. Engines read it as $SEMAPHORE_CACHE_DIR.
	DefaultStartupCachePath = "/semaphore/cache"
	// DefaultStartupCacheBytes bounds a capture when the spec sets no max_bytes.
	DefaultStartupCacheBytes int64 = 10 << 30
	// MinStartupCacheBytes and MaxStartupCacheBytes bound max_bytes.
	MinStartupCacheBytes int64 = 1 << 20
	MaxStartupCacheBytes int64 = 64 << 30
	// MinImageTimeoutS and MaxImageTimeoutS bound image_timeout_s: the wait for the image and
	// the weights before the container starts.
	MinImageTimeoutS = 60
	MaxImageTimeoutS = 7200
	// MinProgressTimeoutS bounds progress_timeout_s from below; the health startup budget
	// bounds it from above.
	MinProgressTimeoutS = 10
	// MaxExtendedAppStart is the hard ceiling of an app start that keeps reporting progress.
	MaxExtendedAppStart = 2 * time.Hour
	// StartupBetweenBudgets covers the steps between the image budget and the app budget
	// (artifact verification, container creation) when the budgets are split.
	StartupBetweenBudgets = 5 * time.Minute

	CaptureAfterReady = "after_ready"
	CaptureNever      = "never"
	PhasesStdout      = "stdout"
)

// Startup is the optional startup contract of a revision.
type Startup struct {
	// Cache asks the platform to keep a startup cache (compile and JIT caches) per GPU type.
	Cache *StartupCache `json:"cache,omitempty"`
	// Phases is where the app reports startup phases: "stdout" for SEMAPHORE_PHASE lines.
	Phases string `json:"phases,omitempty"`
	// ProgressTimeoutS: a phase line or a 503 from the health path within this many seconds
	// extends the app budget; silence for longer fails the start. 10 up to
	// health.startup_timeout_s.
	ProgressTimeoutS int `json:"progress_timeout_s,omitempty"`
	// ImageTimeoutS is the budget for the image and weights, separate from
	// health.startup_timeout_s, which then starts when the container starts. 60-7200.
	ImageTimeoutS int `json:"image_timeout_s,omitempty"`
}

// StartupCache is the writable directory the platform restores before start and captures
// after the first ready start of its key.
type StartupCache struct {
	// Path is the absolute container path; default /semaphore/cache.
	Path string `json:"path,omitempty"`
	// Capture is after_ready (default) or never (restore only, e.g. a catalog cache).
	Capture string `json:"capture,omitempty"`
	// MaxBytes caps a capture; over it nothing is captured. 1 MiB-64 GiB, default 10 GiB.
	MaxBytes int64 `json:"max_bytes,omitempty"`
	// NoDefaultEnv stops the platform from pointing library cache variables into Path.
	NoDefaultEnv bool `json:"no_default_env,omitempty"`
}

// MountPath is the container path of the cache.
func (c *StartupCache) MountPath() string {
	if c == nil {
		return ""
	}
	if c.Path == "" {
		return DefaultStartupCachePath
	}
	return c.Path
}

// CaptureAfterReady reports whether a ready replica of a key without a cache captures one.
func (c *StartupCache) CaptureAfterReady() bool {
	return c != nil && (c.Capture == "" || c.Capture == CaptureAfterReady)
}

// Limit is the largest capture in bytes.
func (c *StartupCache) Limit() int64 {
	switch {
	case c == nil:
		return 0
	case c.MaxBytes == 0:
		return DefaultStartupCacheBytes
	default:
		return c.MaxBytes
	}
}

// DefaultEnv reports whether the platform sets the library cache variables.
func (c *StartupCache) DefaultEnv() bool { return c != nil && !c.NoDefaultEnv }

// StdoutPhases reports whether SEMAPHORE_PHASE lines on stdout are read.
func (s *Startup) StdoutPhases() bool { return s != nil && s.Phases == PhasesStdout }

var cachePathChars = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)

// Paths a cache may not replace or sit inside: system trees, the runtime and secret mounts,
// and the read-only weights.
var (
	reservedCacheTrees = []string{"/proc", "/sys", "/dev", "/etc", "/usr", "/bin", "/sbin", "/lib",
		"/lib32", "/lib64", "/boot", "/run", ArtifactMountRoot}
	reservedCacheDirs = []string{"/root", "/home", "/tmp", "/var", "/opt", "/srv", "/mnt", "/semaphore"}
)

func validCachePath(p string) bool {
	if !cachePathChars.MatchString(p) || path.Clean(p) != p || p == "/" || len(p) > 240 {
		return false
	}
	if slices.Contains(reservedCacheDirs, p) {
		return false
	}
	for _, tree := range reservedCacheTrees {
		if p == tree || strings.HasPrefix(p, tree+"/") {
			return false
		}
	}
	return true
}

func (s *Startup) validate(health Health) error {
	if s.Cache == nil && s.Phases == "" && s.ProgressTimeoutS == 0 && s.ImageTimeoutS == 0 {
		return errors.New("app spec: startup must set cache, phases, progress_timeout_s or image_timeout_s")
	}
	if c := s.Cache; c != nil {
		if c.Path != "" && !validCachePath(c.Path) {
			return errors.New("app spec: startup.cache.path must be a clean absolute path outside system, runtime and artifact directories")
		}
		if c.Capture != "" && c.Capture != CaptureAfterReady && c.Capture != CaptureNever {
			return errors.New("app spec: startup.cache.capture must be after_ready or never")
		}
		if c.MaxBytes != 0 && (c.MaxBytes < MinStartupCacheBytes || c.MaxBytes > MaxStartupCacheBytes) {
			return fmt.Errorf("app spec: startup.cache.max_bytes must be %d-%d", MinStartupCacheBytes, MaxStartupCacheBytes)
		}
	}
	if s.Phases != "" && s.Phases != PhasesStdout {
		return errors.New(`app spec: startup.phases must be "stdout"`)
	}
	if s.ProgressTimeoutS != 0 && (s.ProgressTimeoutS < MinProgressTimeoutS || s.ProgressTimeoutS > health.StartupTimeoutS) {
		return fmt.Errorf("app spec: startup.progress_timeout_s must be %d up to health.startup_timeout_s", MinProgressTimeoutS)
	}
	if s.ImageTimeoutS != 0 && (s.ImageTimeoutS < MinImageTimeoutS || s.ImageTimeoutS > MaxImageTimeoutS) {
		return fmt.Errorf("app spec: startup.image_timeout_s must be %d-%d", MinImageTimeoutS, MaxImageTimeoutS)
	}
	return nil
}

// StartupBudgets are the deadlines of one replica start.
type StartupBudgets struct {
	// Split is false for a spec without a startup block: one budget covers everything.
	Split bool
	// Image bounds the image wait (and the steps before the container starts); 0 unless split.
	Image time.Duration
	// App is the health budget from container start.
	App time.Duration
	// Progress is the silence that fails an app start; 0 when progress is not watched.
	Progress time.Duration
	// AppLimit is the longest the app start may run: App, or the progress ceiling.
	AppLimit time.Duration
	// Overall bounds the whole start, all steps together.
	Overall time.Duration
}

// StartupBudgets derives the start deadlines. Without a startup block the single legacy
// budget is unchanged.
func (s Spec) StartupBudgets() StartupBudgets {
	app := time.Duration(s.Health.StartupTimeoutS) * time.Second
	if s.Startup == nil {
		return StartupBudgets{App: app, AppLimit: app, Overall: app}
	}
	b := StartupBudgets{Split: true, App: app, AppLimit: app, Image: app}
	if s.Startup.ImageTimeoutS > 0 {
		b.Image = time.Duration(s.Startup.ImageTimeoutS) * time.Second
	}
	if s.Startup.ProgressTimeoutS > 0 {
		b.Progress = time.Duration(s.Startup.ProgressTimeoutS) * time.Second
		b.AppLimit = MaxExtendedAppStart
	}
	b.Overall = b.Image + b.AppLimit + StartupBetweenBudgets
	return b
}

// StartupConfigHash is the revision configuration part of the startup cache key: what the
// engine compiles against (command and arguments, environment, GPU set and the declared
// cache path), never scaling or session policy.
func (s Spec) StartupConfigHash() string {
	env := append([]string(nil), s.Env...)
	slices.Sort(env)
	data, _ := json.Marshal(struct {
		Command []string `json:"command"`
		Env     []string `json:"env"`
		GPU     GPU      `json:"gpu"`
		Path    string   `json:"cache_path"`
	}{s.Command, env, s.GPU, s.Startup.cachePath()})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (s *Startup) cachePath() string {
	if s == nil {
		return ""
	}
	return s.Cache.MountPath()
}
