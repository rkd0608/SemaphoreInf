package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/buildexport"
	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/buildworker"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// BuildGuestRunner delivers one grant over a private authenticated channel.
// A command whose admission may have succeeded must never be retried.
type BuildGuestRunner interface {
	Run(context.Context, appdir.BuildJob, appdir.BuildExecution, buildworker.Transfer, io.Writer) error
}

// ConfigureBuildServiceIdentity is called before serving requests, with hashes
// of operator-reviewed inputs. It exposes no private network or credentials.
func (s *Server) ConfigureBuildServiceIdentity(config, manifest, namespace, image, region, account string) {
	s.buildServiceInfo = map[string]string{"config_sha256": config, "ami_manifest_sha256": manifest, "namespace": namespace, "image": image, "region": region, "account": account}
	s.buildServiceInfo["weight_preparation_max_bytes"] = strconv.FormatInt(s.managedPreparationMaxBytes, 10)
}

type supervisedBuildStore interface {
	buildJobStore
	buildExecutionStore
	PendingBuildWork(context.Context, string) ([]appdir.BuildWork, error)
	ClaimBuildJobForConfig(context.Context, string, string) (appdir.BuildJob, error)
	AppendBuildLog(context.Context, string, int64, string, appdir.BuildLog) error
	FailBuildJob(context.Context, string, int64, string) error
}

// RunBuildSupervisor owns at most two attempts per process. Durable leases also
// serialize each organization. Other replicas leave live foreign leases alone;
// expired/lost work is stopped and never automatically relaunched.
func (s *Server) RunBuildSupervisor(ctx context.Context, runner BuildGuestRunner, origin string) error {
	store, ok := s.store.(supervisedBuildStore)
	if !ok || runner == nil || s.buildTransfers == nil || s.buildExecutor == nil {
		return appdir.ErrInvalid
	}
	// Validate this trusted endpoint using the guest's same origin/path rules.
	if err := buildworker.ValidateOrigin(origin); err != nil {
		return err
	}
	var workers sync.WaitGroup
	active := map[string]bool{}
	done := make(chan string, 2)
	defer workers.Wait()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case id := <-done:
			delete(active, id)
		case <-tick.C:
			if err := store.ReconcileBuildJobs(ctx); err != nil {
				continue
			}
			config := ""
			if s.buildServiceInfo != nil {
				config = s.buildServiceInfo["config_sha256"]
			}
			work, err := store.PendingBuildWork(ctx, config)
			if err != nil {
				if ctx.Err() == nil {
					s.log.Warn("build queue read pending")
				}
				continue
			}
			for _, w := range work {
				if active[w.ID] {
					continue
				}
				if w.State == "queued" {
					if len(active) >= 2 {
						continue
					}
					job, err := store.ClaimBuildJobForConfig(ctx, w.ID, config)
					if err != nil {
						continue
					}
					active[w.ID] = true
					workers.Add(1)
					go func() { defer workers.Done(); s.superviseBuild(ctx, store, runner, origin, job); done <- job.ID }()
				} else if w.State == "lost" || w.LeaseExpired {
					// An empty lease can only stop, never authorize launch or publication.
					_, err := store.ReconcileBuildExecution(ctx, w.ID, w.Fence, "", s.buildExecutor, func(appdir.BuildJob) error { return appdir.ErrStateConflict })
					if errors.Is(err, appdir.ErrStateConflict) {
						_ = store.ConfirmBuildJobStopped(ctx, w.ID, w.Fence, "executor_stopped")
					}
				}
			}
		}
	}
}

func (s *Server) superviseBuild(parent context.Context, store supervisedBuildStore, runner BuildGuestRunner, origin string, job appdir.BuildJob) {
	ctx, stop := context.WithDeadline(parent, job.Deadline)
	defer stop()
	// A slow provider, SSH stream or registry write cannot starve lease renewal.
	renewing, renewStop := context.WithCancel(ctx)
	renewed := make(chan struct{})
	go func() {
		defer close(renewed)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-renewing.Done():
				return
			case <-ticker.C:
				call, cancel := context.WithTimeout(renewing, 5*time.Second)
				err := store.RenewBuildJob(call, job.ID, job.Fence, job.Lease)
				cancel()
				if err != nil {
					stop()
					return
				}
			}
		}
	}()
	defer func() {
		renewStop()
		<-renewed
		// Stop is external and may be uncertain. Keep the durable slot/storage pin
		// until positive VM and child cleanup; later supervisors continue this work.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(parent), 35*time.Second)
		defer cancel()
		_ = store.ReconcileBuildJobs(cleanup)
		for cleanup.Err() == nil {
			attempt, err := store.ReconcileBuildExecution(cleanup, job.ID, job.Fence, "", s.buildExecutor, func(appdir.BuildJob) error { return appdir.ErrStateConflict })
			if err == nil && attempt.State == "stopped" {
				return
			}
			if errors.Is(err, appdir.ErrStateConflict) && store.ConfirmBuildJobStopped(cleanup, job.ID, job.Fence, "executor_stopped") == nil {
				return
			}
			if !buildWait(cleanup, time.Second) {
				return
			}
		}
		s.log.Warn("build cleanup pending", "job", job.ID)
	}()
	var attempt appdir.BuildExecution
	for ctx.Err() == nil {
		current, err := store.ReconcileBuildExecution(ctx, job.ID, job.Fence, job.Lease, s.buildExecutor, func(j appdir.BuildJob) error {
			return buildsource.VerifyRetained(ctx, filepath.Join(s.sourceRoot, j.UploadID), j.Manifest)
		})
		if err != nil && !errors.Is(err, appdir.ErrBuildExecutionUnknown) {
			return
		}
		attempt = current
		if attempt.State == "running" {
			break
		}
		if attempt.State == "stopped" {
			return
		}
		if !buildWait(ctx, time.Second) {
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	request := appdir.BuildPublicationRequest{JobID: job.ID, AttemptID: attempt.AttemptID, Fence: job.Fence, Lease: job.Lease}
	transfer, err := s.buildTransfers.CreateBuildTransfer(ctx, request)
	if err != nil || transfer.SourceToken == "" {
		return
	} // lost grant admission is never reissued
	log := &buildLogWriter{ctx: ctx, store: store, job: job}
	runErr := runner.Run(ctx, job, attempt, buildworker.Transfer{URL: origin + "/v1/build-transfers/" + transfer.ID,
		SourceSHA256: job.SourceSHA256, SourceToken: transfer.SourceToken, OutputToken: transfer.OutputToken, ExpiresAt: transfer.ExpiresAt}, log)
	output, err := s.buildTransfers.BuildTransferOutput(ctx, job.ID, transfer.ID)
	if err != nil {
		if ctx.Err() == nil {
			_ = store.FailBuildJob(ctx, job.ID, job.Fence, job.Lease)
		}
		return
	}
	// A lost guest acknowledgement is harmless when the trusted receiver has the
	// exact export. The receiver, not the guest exit status, owns this receipt.
	_ = runErr
	request.ArchiveBytes, request.ArchiveSHA256 = output.ArchiveBytes, output.ArchiveSHA256
	for ctx.Err() == nil {
		err = s.completeBuildTransfer(ctx, request, output.ID)
		if err == nil {
			return
		}
		if errors.Is(err, buildexport.ErrTagConflict) || errors.Is(err, appdir.ErrInvalid) {
			_ = store.FailBuildJob(ctx, job.ID, job.Fence, job.Lease)
			return
		}
		if errors.Is(err, appdir.ErrStateConflict) || errors.Is(err, appdir.ErrForbidden) || errors.Is(err, appdir.ErrNotFound) {
			return
		}
		if !buildWait(ctx, time.Second) {
			return
		}
	}
}

func (s *Server) completeBuildTransfer(ctx context.Context, request appdir.BuildPublicationRequest, id string) error {
	store := s.store.(buildPublicationStore)
	pub, err := store.CheckBuildPublication(ctx, request)
	if err != nil {
		return err
	}
	if pub.PublishedAt == nil {
		if input, ok := s.store.(interface {
			BuildPublicationSpec(context.Context, appdir.BuildPublicationRequest) (json.RawMessage, error)
		}); ok {
			raw, err := input.BuildPublicationSpec(ctx, request)
			if err != nil {
				return err
			}
			spec, err := appspec.Parse(raw)
			if err != nil {
				return appdir.ErrInvalid
			}
			if spec.Artifacts != nil {
				if s.objects == nil {
					return appdir.ErrInvalid
				}
				if err := s.objects.VerifyCompleted(ctx, pub.Org, spec); err != nil {
					return err
				}
			}
		}
		if status, _ := s.checkRegistryStorage(ctx, pub.Org); status != 0 {
			return errors.New("registry storage unavailable")
		}
		file, err := os.Open(s.buildTransferPath(id))
		if err != nil {
			return err
		}
		defer file.Close()
		verified, err := buildexport.Verify(ctx, file, s.sourceRoot, request.ArchiveSHA256)
		if err != nil {
			return fmt.Errorf("%w: invalid OCI export", appdir.ErrInvalid)
		}
		defer verified.Close()
		if verified.Receipt().ArchiveBytes != request.ArchiveBytes {
			return appdir.ErrInvalid
		}
		if _, err = s.publishVerifiedBuild(ctx, store, request, verified); err != nil {
			return err
		}
	}
	_, err = store.HandoffBuildPublication(ctx, request)
	return err
}

type buildLogWriter struct {
	ctx   context.Context
	store supervisedBuildStore
	job   appdir.BuildJob
	next  int64
}

func (w *buildLogWriter) Write(data []byte) (int, error) {
	written := 0
	for len(data) > 0 {
		size := min(4096, len(data))
		part := data[:size]
		if err := w.store.AppendBuildLog(w.ctx, w.job.ID, w.job.Fence, w.job.Lease, appdir.BuildLog{Sequence: w.next, Content: part}); err != nil {
			return written, err
		}
		written += size
		data = data[size:]
		w.next++
	}
	return written, nil
}
func buildWait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
