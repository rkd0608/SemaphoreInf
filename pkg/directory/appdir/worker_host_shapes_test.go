package appdir

import (
	"fmt"
	"testing"
)

func TestPgSharedHostOrdinaryCPUAndMultiGPURequirementsKeepTheirSpecCounts(t *testing.T) {
	for _, count := range []int{0, 1, 2, 4, 8} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			f := newHostFixture(t)
			spec := f.spec
			spec.GPU.Count = count
			if count == 0 {
				spec.GPU.Type = ""
			}
			staged, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, "shape", f.specJSON(spec), f.digest(spec), nil, f.proof)
			if err != nil {
				t.Fatal(err)
			}
			f.prepare(staged.RevisionID)
			f.revision = staged.RevisionID
			if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_org_revision_state SET active_revision_id=$1,desired_revision_id=$1 WHERE org_id=$2 AND app=$3`, f.revision, f.org, fleetApp); err != nil {
				t.Fatal(err)
			}
			allocation, err := f.allocate()
			if err != nil || allocation.State != AllocRunning {
				t.Fatal(allocation, err)
			}
			a := f.assignment(t, allocation.ID)
			if len(a.Devices) != count {
				t.Fatal("GPU request rewritten", count, a)
			}
			var recorded string
			if err := f.s.pool.QueryRow(f.ctx, `SELECT spec_sha256 FROM app_allocations WHERE allocation_id=$1`, allocation.ID).Scan(&recorded); err != nil || recorded != f.digest(spec) {
				t.Fatal("immutable spec binding changed", recorded, err)
			}
		})
	}
}
