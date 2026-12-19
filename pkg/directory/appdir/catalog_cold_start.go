package appdir

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

// Measured cold-start estimate (ADR-153 controller item 4). A catalog start is charged the
// measured p95 of its revision's recent fresh starts (intent to the first passed gateway
// probe), read from the start timelines. Each catalog revision is its own app with one GPU
// type and count, so its allocations are the revision on its GPU class. With too few samples
// the fixed CatalogColdStartSeconds stays the estimate.
//
// Starts that restored a startup cache (a "hit" on the timeline) are left out: whether the next
// start hits is not known when it is charged, so the estimate is always that of a start that
// misses, and a run of fast hits never lets a miss be charged below its cost against the loss
// cap.

const (
	// coldStartSampleMin is how many measured starts replace the fixed estimate.
	coldStartSampleMin = 3
	// coldStartSampleMax bounds the starts read, most recent first.
	coldStartSampleMax = 50
	// coldStartSampleWindow is how far back starts count.
	coldStartSampleWindow = 30 * 24 * time.Hour
	// MinCatalogColdStartSeconds and MaxCatalogColdStartSeconds bound a measured estimate.
	MinCatalogColdStartSeconds = 60
	MaxCatalogColdStartSeconds = 2 * 60 * 60
)

// measuredColdStart turns measured start durations into the charged estimate: the
// nearest-rank p95 rounded up to a second and bounded, or the fixed estimate with too few.
func measuredColdStart(samples []float64) (seconds int64, measured bool) {
	if len(samples) < coldStartSampleMin {
		return CatalogColdStartSeconds, false
	}
	p95 := percentileOf(append([]float64(nil), samples...), 95)
	v := int64(math.Ceil(*p95))
	return min(max(v, MinCatalogColdStartSeconds), MaxCatalogColdStartSeconds), true
}

// catalogColdStartSeconds is the warm-up a start of this revision is charged for.
func catalogColdStartSeconds(ctx context.Context, tx pgx.Tx, model, rev string, now time.Time) (int64, error) {
	var app string
	err := tx.QueryRow(ctx, `SELECT app FROM catalog_revisions WHERE model_id=$1 AND revision_id=$2::date`, model, rev).Scan(&app)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("cold start seconds: %w", err)
	}
	ok, err := hasStartTimelines(ctx, tx)
	if err != nil || !ok {
		return CatalogColdStartSeconds, err
	}
	samples, err := revisionStartSamples(ctx, tx, app, now)
	if err != nil {
		return 0, err
	}
	seconds, _ := measuredColdStart(samples)
	return seconds, nil
}

// revisionStartSamples reads the recent fresh starts of one app in seconds that did not restore
// a startup cache: from its allocation's recorded intent to the first gateway-path admission of
// that allocation's replicas.
func revisionStartSamples(ctx context.Context, tx pgx.Tx, app string, now time.Time) ([]float64, error) {
	rows, err := tx.Query(ctx, `
WITH launches AS (
  SELECT a.allocation_id,
         (SELECT min(t.at) FROM app_allocation_timeline t WHERE t.allocation_id=a.allocation_id AND t.name=$2) AS intent,
         (SELECT min(rt.at) FROM app_replica_timeline rt JOIN app_replicas p ON p.replica_id=rt.replica_id
          WHERE p.agent_id=a.allocation_id AND rt.kind='gateway_path') AS admittable,
         EXISTS (SELECT 1 FROM app_replica_timeline rt JOIN app_replicas p ON p.replica_id=rt.replica_id
          WHERE p.agent_id=a.allocation_id AND rt.kind='startup_cache' AND rt.name='hit') AS cache_hit
  FROM app_allocations a
  WHERE a.app=$1 AND a.org_revision_id IS NOT NULL AND a.created_at >= $3::timestamptz - make_interval(secs => $4)
  ORDER BY a.created_at DESC LIMIT $5)
SELECT EXTRACT(EPOCH FROM admittable - intent)::float8 FROM launches
WHERE intent IS NOT NULL AND admittable IS NOT NULL AND admittable > intent AND NOT cache_hit`,
		app, LaunchIntent, now, coldStartSampleWindow.Seconds(), coldStartSampleMax)
	if err != nil {
		return nil, fmt.Errorf("cold start samples: %w", err)
	}
	samples, err := pgx.CollectRows(rows, pgx.RowTo[float64])
	if err != nil {
		return nil, fmt.Errorf("cold start samples: %w", err)
	}
	return samples, nil
}
