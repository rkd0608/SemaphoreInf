package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// allowSession spends the shared per-org and per-credential admission tokens. credential is
// the raw API key or grant: only a hash of it names the bucket.
func (rp *RealtimeProxy) allowSession(ctx context.Context, caller realtime.Caller, credential string) error {
	if err := rp.takeShared(ctx, "session:org:"+caller.OrgID, rp.cfg.OrgSessionsPerMinute, rp.cfg.OrgSessionBurst); err != nil {
		return err
	}
	if credential == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(credential))
	return rp.takeShared(ctx, "session:key:"+hex.EncodeToString(sum[:16]), rp.cfg.KeySessionsPerMinute, rp.cfg.KeySessionBurst)
}

// takeShared spends one token from a shared bucket; a zero rate is no limit. A limiter error
// is logged and lets the request through.
func (rp *RealtimeProxy) takeShared(ctx context.Context, bucket string, perMinute, burst int) error {
	if perMinute <= 0 || rp.cfg.RateLimiter == nil {
		return nil
	}
	ok, retry, err := rp.cfg.RateLimiter.TakeRateToken(ctx, bucket, perMinute, burst)
	if err != nil {
		rp.cfg.Logger.Warn("realtime rate limiter unavailable; allowing", "error", err)
		return nil
	}
	if ok {
		return nil
	}
	refusal := *realtime.ErrRateLimited
	refusal.RetryAfter = max(retry.Round(time.Second), time.Second)
	return &refusal
}
