package appdir

import (
	"strings"
	"testing"
	"time"
)

// limitedProvider is a prepared provider whose capabilities the test can change.
type limitedProvider struct {
	*preparedFake
	caps PreparedWorkerCapabilities
}

func (p *limitedProvider) PreparedWorkerCapabilities() PreparedWorkerCapabilities { return p.caps }

// 2026-11-18 local WebRTC run: no worker ever started and nothing said why. A revision no
// provider can place is reported in app status with the reason, and cleared once placed.
func TestPgPlacementBlockIsReportedAndCleared(t *testing.T) {
	provider := &limitedProvider{preparedFake: &preparedFake{fakeProvider: newFake(), revisions: map[string]string{}}}
	provider.caps = provider.preparedFake.PreparedWorkerCapabilities()
	provider.caps.CustomImages = false
	f := newPreparedFleetWith(t, provider)
	f.scale(ScaleReport{Unallocatable: 1})
	app, err := f.s.OrgAppRuntimeStatus(f.ctx, f.key, f.org, fleetApp)
	if err != nil {
		t.Fatal(err)
	}
	block := app.Runtime.PlacementBlocked
	if block == nil || block.Revision != f.active() || !strings.Contains(block.Reason, "pinned worker image") ||
		time.Since(block.Since) > time.Minute {
		t.Fatalf("placement block not reported: %+v", block)
	}
	// The next pass keeps the first time it was seen.
	f.scale(ScaleReport{Unallocatable: 1})
	again, _ := f.s.OrgAppRuntimeStatus(f.ctx, f.key, f.org, fleetApp)
	if again.Runtime.PlacementBlocked == nil || !again.Runtime.PlacementBlocked.Since.Equal(block.Since) {
		t.Fatalf("repeated block changed: %+v", again.Runtime.PlacementBlocked)
	}
	provider.caps.CustomImages = true
	f.scale(ScaleReport{Allocated: 1})
	placed, _ := f.s.OrgAppRuntimeStatus(f.ctx, f.key, f.org, fleetApp)
	if placed.Runtime.PlacementBlocked != nil {
		t.Fatalf("block kept after the revision was placed: %+v", placed.Runtime.PlacementBlocked)
	}
}
