package appdir

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestServingCacheExpiresDropsAndStaysBounded(t *testing.T) {
	c := newServingCache()
	var mu sync.Mutex
	now := time.Unix(1_000_000, 0)
	c.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	rec := AppRecord{App: "echo", TenantID: "org_a", SpecSHA256: "d1", State: "active"}
	c.put("echo", rec, appspec.Spec{Name: "echo"})
	if got, spec, ok := c.get("echo"); !ok || got.SpecSHA256 != "d1" || spec.Name != "echo" {
		t.Fatalf("fresh entry: %v %v %v", got, spec, ok)
	}
	mu.Lock()
	now = now.Add(servingCacheTTL + time.Second)
	mu.Unlock()
	if _, _, ok := c.get("echo"); ok {
		t.Fatal("an entry older than the TTL was served")
	}
	c.put("echo", rec, appspec.Spec{})
	c.drop("echo")
	if _, _, ok := c.get("echo"); ok {
		t.Fatal("a dropped entry was served")
	}
	for i := range servingCacheEntries + 5 {
		c.put("app-"+strconv.Itoa(i), rec, appspec.Spec{})
	}
	c.mu.Lock()
	held := len(c.entries)
	c.mu.Unlock()
	if held > servingCacheEntries {
		t.Fatalf("cache holds %d entries, bound %d", held, servingCacheEntries)
	}
}
