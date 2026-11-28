package appdir

import (
	"context"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Serving-spec cache bounds (plan 24 A4).
const (
	servingCacheTTL     = 30 * time.Second
	servingCacheEntries = 4096
)

// servingCache keeps each app's serving record and parsed spec in gateway memory, so a warm
// admission does not read and parse the registry first. It is safe to serve stale: every
// admission transaction re-reads the registry row under a share lock and refuses a digest,
// state or tenant that no longer matches (errRevisionChanged / errAppUnavailable), and the
// gateway then drops the entry and reads it again.
type servingCache struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]servingEntry
}

type servingEntry struct {
	rec     AppRecord
	spec    appspec.Spec
	fetched time.Time
}

func newServingCache() *servingCache {
	return &servingCache{now: time.Now, entries: map[string]servingEntry{}}
}

func (c *servingCache) get(app string) (AppRecord, appspec.Spec, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[app]
	if !ok || c.now().Sub(entry.fetched) > servingCacheTTL {
		return AppRecord{}, appspec.Spec{}, false
	}
	return entry.rec, entry.spec, true
}

func (c *servingCache) put(app string, rec AppRecord, spec appspec.Spec) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= servingCacheEntries {
		c.entries = map[string]servingEntry{}
	}
	c.entries[app] = servingEntry{rec: rec, spec: spec, fetched: c.now()}
}

func (c *servingCache) drop(app string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, app)
}

// cachedServingApp answers from the cache when the cached record serves this tenant. Anything
// else, including a cached record that would refuse, is read fresh, so a stale entry can delay
// nothing and refuse nothing on its own.
func (g *Gateway) cachedServingApp(ctx context.Context, tenant, app string) (AppRecord, appspec.Spec, error) {
	if rec, spec, ok := g.serving.get(app); ok && rec.State == "active" && rec.TenantID == tenant {
		return rec, spec, nil
	}
	rec, spec, err := g.servingApp(ctx, tenant, app)
	if err != nil {
		g.serving.drop(app)
		return rec, spec, err
	}
	g.serving.put(app, rec, spec)
	return rec, spec, nil
}
