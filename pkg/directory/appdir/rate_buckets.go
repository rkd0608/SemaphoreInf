package appdir

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

const maxRateBucketName = 200

var errRateBucket = errors.New("rate bucket: want a name of 1-200 bytes and positive limits")

// TakeRateToken spends one token from bucket, a token bucket of burst tokens refilled at
// perMinute, shared by every gateway (migration 0126). It answers whether the token was
// granted and, when not, how long until one is. One statement: concurrent takes serialize on
// the row and never grant past the burst.
func (s *Store) TakeRateToken(ctx context.Context, bucket string, perMinute, burst int) (bool, time.Duration, error) {
	if bucket == "" || len(bucket) > maxRateBucketName || perMinute <= 0 || burst <= 0 {
		return false, 0, errRateBucket
	}
	perSecond := float64(perMinute) / 60
	var left float64
	err := s.pool.QueryRow(ctx, `
INSERT INTO app_rate_buckets AS b (bucket, tokens, updated_at) VALUES ($1, $3::float8-1, clock_timestamp())
ON CONFLICT (bucket) DO UPDATE
SET tokens=LEAST($3::float8, b.tokens+EXTRACT(epoch FROM clock_timestamp()-b.updated_at)*$2::float8)-1,
    updated_at=clock_timestamp()
WHERE LEAST($3::float8, b.tokens+EXTRACT(epoch FROM clock_timestamp()-b.updated_at)*$2::float8)>=1
RETURNING tokens`, bucket, perSecond, burst).Scan(&left)
	if err == nil {
		return true, 0, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, 0, err
	}
	// Refused: read what is left to say when the next token comes.
	err = s.pool.QueryRow(ctx, `
SELECT LEAST($2::float8, tokens+EXTRACT(epoch FROM clock_timestamp()-updated_at)*$3::float8)
FROM app_rate_buckets WHERE bucket=$1`, bucket, burst, perSecond).Scan(&left)
	if errors.Is(err, pgx.ErrNoRows) {
		// Pruned between the two statements: the bucket is full again, so the caller may retry.
		return false, time.Second, nil
	}
	if err != nil {
		return false, 0, err
	}
	wait := time.Duration(math.Ceil(math.Max(1-left, 0)/perSecond*1000)) * time.Millisecond
	return false, max(wait, time.Second), nil
}

// PruneRateBuckets deletes buckets untouched for idle (they are full again) and answers how
// many it removed.
func (s *Store) PruneRateBuckets(ctx context.Context, idle time.Duration) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM app_rate_buckets WHERE updated_at <= clock_timestamp()-make_interval(secs=>$1)`, idle.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
