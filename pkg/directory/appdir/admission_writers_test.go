package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// C4 exercises the real control/lifecycle writers, with lock_timeout longer than
// PostgreSQL's deadlock detector so a cycle cannot hide as a 500ms refusal.
func TestPgAdmissionConcurrentLifecycleWriters(t *testing.T) {
	for _, mode := range []string{"go", "function"} {
		for _, writer := range []string{"revision", "policy", "issuer", "gateway", "agent", "sweep"} {
			t.Run(mode+"/"+writer, func(t *testing.T) {
				f := functionFixture(t)
				if err := f.s.SetAdmissionMode(mode); err != nil {
					t.Fatal(err)
				}
				f.s.SetAdmissionTimeouts(AdmissionTimeouts{Lock: 3 * time.Second, Statement: 5 * time.Second})
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				if _, err := f.s.pool.Exec(ctx, `UPDATE app_replicas SET capacity=64 WHERE replica_id=$1`, f.replica); err != nil {
					t.Fatal(err)
				}
				rec, _, err := f.a.cachedServingApp(ctx, f.org, f.app)
				if err != nil {
					t.Fatal(err)
				}
				claims := make([]*grantClaim, 24)
				for i := range claims {
					claims[i], err = f.a.grantClaim(ctx, f.grant(t, ctx), f.app)
					if err != nil {
						t.Fatal(err)
					}
					claims[i].queueUntil = time.Now().Add(time.Minute)
				}
				if _, err := f.a.AcquireGrant(ctx, f.grant(t, ctx), f.app); err != nil {
					t.Fatal(err)
				}
				var op OrgDeployment
				if writer == "revision" {
					var raw []byte
					if err := f.s.pool.QueryRow(ctx, `SELECT spec FROM app_registry WHERE app=$1`, f.app).Scan(&raw); err != nil {
						t.Fatal(err)
					}
					var spec appspec.Spec
					if err := json.Unmarshal(raw, &spec); err != nil {
						t.Fatal(err)
					}
					spec.Session.IdleTimeoutS++
					raw, err = json.Marshal(spec)
					if err != nil {
						t.Fatal(err)
					}
					digest, err := spec.Digest()
					if err != nil {
						t.Fatal(err)
					}
					op, err = f.s.StageOrgDeployment(ctx, f.owner, f.org, f.app, "writer-race", raw, digest, nil)
					if err != nil {
						t.Fatal(err)
					}
					d := LocalRolloutDirectory{Store: f.s, App: f.app}
					_, _, ok, err := d.ClaimSlot(ctx, f.agent, SlotClaim{ReplicaID: "writer-candidate", Host: "127.0.0.1", Port: 9876})
					if err != nil || !ok {
						t.Fatal(ok, err)
					}
					if err := d.Transition(ctx, f.agent, "writer-candidate", StateStarting, StateReady); err != nil {
						t.Fatal(err)
					}
				}
				start := make(chan struct{})
				results := make(chan error, len(claims)+1)
				var wg sync.WaitGroup
				for _, claim := range claims {
					wg.Go(func() {
						<-start
						_, err := f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, claim)
						results <- err
					})
				}
				wg.Go(func() {
					<-start
					var err error
					switch writer {
					case "revision":
						_, err = f.s.PromoteOrgDeployment(ctx, f.owner, f.org, f.app, op.ID)
					case "policy":
						err = f.s.SetOrgSessionLimit(ctx, f.org, "", 4)
					case "issuer":
						var keyID string
						err = f.s.pool.QueryRow(ctx, `SELECT key_id FROM app_org_service_keys WHERE token_hash=$1`, hashKey(f.issuer)).Scan(&keyID)
						if err == nil {
							err = f.s.RevokeOrgServiceKey(ctx, f.owner, f.org, keyID)
						}
					case "gateway":
						_, err = f.s.Join(ctx, KindGateway, f.a.member.ID, "rejoined", time.Minute)
					case "agent":
						_, err = f.s.Join(ctx, KindAgent, f.agent.ID, "rejoined", time.Minute)
					case "sweep":
						_, err = f.s.Sweep(ctx)
					}
					if err != nil {
						err = fmt.Errorf("writer %s: %w", writer, err)
					}
					results <- err
				})
				close(start)
				wg.Wait()
				close(results)
				for err := range results {
					var pgErr *pgconn.PgError
					if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
						t.Fatalf("deadlock: %v", err)
					}
					if err != nil && len(err.Error()) >= 7 && err.Error()[:7] == "writer " {
						t.Error(err)
					} else if err != nil && !errors.Is(err, ErrFenced) && !errors.Is(err, ErrNoCapacity) && !errors.Is(err, errRevisionChanged) && !errors.Is(err, appcontrol.ErrSessionQuota) && !errors.Is(err, appcontrol.ErrSessionGrant) && !errors.Is(err, appcontrol.ErrOverloaded) && !errors.Is(err, errReplicasBusy) {
						t.Errorf("unexpected admission result: %v", err)
					}
				}
				if ctx.Err() != nil {
					t.Fatal("writer race exceeded bound", ctx.Err())
				}
				var bad int
				if err := f.s.pool.QueryRow(ctx, `SELECT count(*) FROM app_replicas r WHERE r.held>r.capacity OR r.held<0 OR r.held<>(SELECT count(*) FROM app_sessions s WHERE s.replica_id=r.replica_id AND s.state<>'ended')`).Scan(&bad); err != nil {
					t.Fatal(err)
				}
				if bad != 0 {
					t.Fatal("writer race violated held invariant", bad)
				}
			})
		}
	}
}

// The audit insert takes an organization FK lock. Reconciliation must acquire
// the organization before registry/keys, just like admission and archive do.
func TestPgDeletionReconcileSkipsLockedOrganization(t *testing.T) {
	f := functionFixture(t)
	ctx := t.Context()
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_replicas SET state='removed',stop_confirmed=true; UPDATE app_org_revision_state SET delete_requested_at=clock_timestamp()`); err != nil {
		t.Fatal(err)
	}
	tx, err := f.s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `SELECT org_id FROM app_organizations WHERE org_id=$1 FOR UPDATE`, f.org); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	done, err := f.s.ReconcileOrgAppDeletions(bounded)
	if err != nil || len(done) != 0 {
		t.Fatal("reconciler waited with registry lock ahead of organization", done, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	done, err = f.s.ReconcileOrgAppDeletions(ctx)
	if err != nil || len(done) != 1 {
		t.Fatal("unlocked organization did not reconcile", done, err)
	}
}
