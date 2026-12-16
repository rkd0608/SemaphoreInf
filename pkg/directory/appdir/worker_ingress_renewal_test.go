package appdir

import (
	"context"
	"crypto/x509"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"testing"
	"time"
)

func TestPgWorkerIngressRenewalPreservesAuthorityAndRefusesDeadEpochs(t *testing.T) {
	for _, ending := range []string{"superseded", "expired", "terminating", "release_requested"} {
		t.Run(ending, func(t *testing.T) {
			f := newPreparedFleet(t)
			f.cfg.MaxAllocations = 1
			f.scale(ScaleReport{Allocated: 1})
			id := f.open()[f.active()][0]
			m := f.ready(id, "renewal-replica")
			authority, _, _, err := ingress.GenerateAuthority(24 * time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			front, err := ingress.NewWorker(1, func(context.Context, string, int64) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			csr, err := front.NewCSR()
			if err != nil {
				t.Fatal(err)
			}
			snapshot := func() string {
				var s string
				err := f.s.pool.QueryRow(f.ctx, `SELECT jsonb_build_array(e.agent_epoch,e.agent_token_hash,e.artifact_verified_epoch,e.artifact_verified_at,r.generation,r.state,r.held)::text FROM app_worker_enrollment e JOIN app_replicas r ON r.agent_id=e.allocation_id WHERE e.allocation_id=$1`, id).Scan(&s)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			before := snapshot()
			cert, err := f.s.PreparedWorkers().RenewIngress(f.ctx, m, authority, csr, 12*time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			if err := front.Install(ingress.WorkerIdentity(id, m.Epoch), cert, authority.CA()); err != nil {
				t.Fatal(err)
			}
			leaf, err := x509.ParseCertificate(cert)
			if err != nil || leaf.URIs[0].String() != ingress.WorkerIdentity(id, m.Epoch) {
				t.Fatalf("identity: %v", err)
			}
			if snapshot() != before {
				t.Fatal("certificate renewal changed epoch, token, artifact verification or replica authority")
			}
			switch ending {
			case "superseded":
				_, err = f.s.Join(f.ctx, KindAgent, id, "127.0.0.1", time.Minute)
			case "expired":
				_, err = f.s.pool.Exec(f.ctx, `UPDATE app_members SET expires_at=clock_timestamp()-interval '1 second' WHERE member_id=$1`, id)
			case "terminating":
				_, err = f.s.pool.Exec(f.ctx, `UPDATE app_allocations SET state='terminating' WHERE allocation_id=$1`, id)
			case "release_requested":
				_, err = f.s.pool.Exec(f.ctx, `UPDATE app_allocations SET release_requested_at=clock_timestamp() WHERE allocation_id=$1`, id)
			}
			if err != nil {
				t.Fatal(err)
			}
			cert, err = f.s.PreparedWorkers().RenewIngress(f.ctx, m, authority, csr, 12*time.Hour)
			if err == nil || len(cert) != 0 {
				t.Fatalf("%s epoch received a certificate", ending)
			}
		})
	}
}
