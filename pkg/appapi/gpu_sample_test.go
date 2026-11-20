package appapi

import (
	"context"
	"errors"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type gpuStoreFake struct {
	member appdir.Member
	gpus   []appdir.GPUReading
}

func (f *gpuStoreFake) PutGPUSample(_ context.Context, m appdir.Member, gpus []appdir.GPUReading) (appdir.GPUSampleResult, error) {
	f.member, f.gpus = m, gpus
	return appdir.GPUSampleResult{}, nil
}

func TestPutGPUSampleForwardsOrSaysOff(t *testing.T) {
	ctx := context.Background()
	m := appdir.Member{ID: "w-1", Kind: appdir.KindAgent, Epoch: 3}
	gpus := []appdir.GPUReading{{Name: "H100", UtilPct: 10, MemUsedMiB: 1, MemTotalMiB: 2}}
	if _, err := putGPUSample(ctx, &gpuStoreFake{}, agentRequest{Member: m}); !errors.Is(err, appdir.ErrInvalid) {
		t.Fatalf("empty sample: %v", err)
	}
	store := &gpuStoreFake{}
	if _, err := putGPUSample(ctx, store, agentRequest{Member: m, GPUs: gpus}); err != nil || store.member != m || len(store.gpus) != 1 {
		t.Fatalf("forwarded %+v %v", store, err)
	}
	res, err := putGPUSample(ctx, struct{}{}, agentRequest{Member: m, GPUs: gpus})
	if err != nil || !res.(appdir.GPUSampleResult).Off {
		t.Fatalf("a directory without samples: %+v %v", res, err)
	}
}
