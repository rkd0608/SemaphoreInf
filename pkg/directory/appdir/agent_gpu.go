package appdir

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// ErrNoGPUs is what a GPU sampler returns on a host without GPUs; sampling then stops.
var ErrNoGPUs = errors.New("appdir: host has no GPU")

// SampleGPUFunc reads the host's devices once.
type SampleGPUFunc func(ctx context.Context) ([]GPUReading, error)

type gpuTiming struct {
	every, offPause time.Duration
}

var defaultGPUTiming = gpuTiming{every: 10 * time.Second, offPause: 5 * time.Minute}

// runGPUSampler reports the host's GPUs every tick until ctx ends (ADR-107). A sample that fails
// is skipped; a directory that does not want samples is asked again after offPause.
func runGPUSampler(ctx context.Context, dir GPUSampleDirectory, member Member, sample SampleGPUFunc, timing gpuTiming, log *slog.Logger) {
	wait := time.Duration(0)
	lastErr := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = timing.every
		gpus, err := sample(ctx)
		if errors.Is(err, ErrNoGPUs) {
			log.Info("no GPU on this host; GPU sampling is off", "error", err)
			return
		}
		if err == nil {
			var res GPUSampleResult
			res, err = dir.PutGPUSample(ctx, member, gpus)
			if err == nil && res.Off {
				wait = timing.offPause
			}
		}
		if err != nil && ctx.Err() == nil && err.Error() != lastErr {
			log.Warn("GPU sample not reported", "error", err)
		}
		if err != nil {
			lastErr = err.Error()
		} else {
			lastErr = ""
		}
	}
}
