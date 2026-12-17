package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/buildexport"
)

type BuildPublicationRequest struct {
	JobID, AttemptID, Lease, ArchiveSHA256 string
	Fence, ArchiveBytes                    int64
}

type BuildPublication struct {
	OperationID string              `json:"operation_id"`
	Org         string              `json:"organization"`
	App         string              `json:"app"`
	AttemptID   string              `json:"attempt_id"`
	Fence       int64               `json:"fence"`
	Source      string              `json:"source_sha256"`
	Tag         string              `json:"tag,omitempty"`
	Receipt     buildexport.Receipt `json:"receipt"`
	PublishedAt *time.Time          `json:"published_at,omitempty"`
	RevisionID  string              `json:"revision_id,omitempty"`
}

func (p BuildPublication) image() appspec.ResolvedImage {
	repository := p.Tag[:strings.LastIndex(p.Tag, ":")]
	return appspec.ResolvedImage{Reference: repository + "@" + p.Receipt.ManifestSHA256,
		ConfigDigest: p.Receipt.ConfigSHA256, Platform: p.Receipt.Platform}
}

func (s *Store) buildPublicationTx(ctx context.Context, request BuildPublicationRequest,
	run func(pgx.Tx, managedDeployment, BuildJob, *BuildPublication) error) (BuildPublication, error) {
	var pub BuildPublication
	err := s.buildJobTx(ctx, request.JobID, func(tx pgx.Tx, op managedDeployment, job BuildJob, archived bool) error {
		if job.Fence != request.Fence || len(request.Lease) != 68 {
			return ErrStateConflict
		}
		attempt, err := readBuildExecution(ctx, tx, job.ID, job.Fence)
		if err != nil || attempt.AttemptID != request.AttemptID {
			if err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
			return ErrStateConflict
		}
		pub = BuildPublication{OperationID: op.ID, Org: job.Organization, App: op.App, AttemptID: attempt.AttemptID,
			Fence: job.Fence, Source: job.SourceSHA256, RevisionID: op.RevisionID}
		err = tx.QueryRow(ctx, `
SELECT tag,receipt,published_at FROM app_build_publications
WHERE job_id=$1 AND fence=$2 AND attempt_id=$3 AND operation_id=$4 AND upload_id=$5 AND source_sha256=$6`,
			job.ID, job.Fence, attempt.AttemptID, op.ID, job.UploadID, job.SourceSHA256).
			Scan(&pub.Tag, &pub.Receipt, &pub.PublishedAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if pub.Tag != "" && (pub.Receipt.ArchiveSHA256 != request.ArchiveSHA256 || pub.Receipt.ArchiveBytes != request.ArchiveBytes) {
			return ErrStateConflict
		}
		// A completed handoff is read-only, including after executor cleanup.
		if op.RevisionID != "" && pub.PublishedAt != nil {
			return nil
		}
		if err := validateLiveBuildAttempt(ctx, tx, op, job, archived, attempt, hashKey(request.Lease)); err != nil {
			return err
		}
		if run == nil {
			return nil
		}
		return run(tx, op, job, &pub)
	})
	return pub, err
}

func (s *Store) CheckBuildPublication(ctx context.Context, request BuildPublicationRequest) (BuildPublication, error) {
	return s.buildPublicationTx(ctx, request, nil)
}

// BeginBuildPublication records the exact verified export and registry access
// before the publisher issues a credential. A replacement request may only
// publish the same export under the same attempt tag.
func (s *Store) BeginBuildPublication(ctx context.Context, request BuildPublicationRequest, verified *buildexport.Verified, layout appregistry.Layout) (BuildPublication, RegistryAccess, error) {
	if verified == nil {
		return BuildPublication{}, RegistryAccess{}, ErrInvalid
	}
	receipt := verified.Receipt()
	if receipt.ArchiveSHA256 != request.ArchiveSHA256 || receipt.ArchiveBytes != request.ArchiveBytes {
		return BuildPublication{}, RegistryAccess{}, ErrInvalid
	}
	var access RegistryAccess
	pub, err := s.buildPublicationTx(ctx, request, func(tx pgx.Tx, op managedDeployment, job BuildJob, pub *BuildPublication) error {
		if pub.PublishedAt != nil {
			return nil
		}
		repository, err := layout.Repository(pub.Org, pub.App)
		if err != nil {
			return err
		}
		tag := layout.Registry + "/" + repository + ":build-" + pub.AttemptID
		if pub.Tag != "" && (pub.Tag != tag || pub.Receipt != receipt) {
			return ErrStateConflict
		}
		if pub.Tag == "" {
			_, err := tx.Exec(ctx, `
INSERT INTO app_build_publications(job_id,operation_id,attempt_id,fence,upload_id,source_sha256,tag,receipt)
VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, job.ID, op.ID, pub.AttemptID, pub.Fence, job.UploadID, pub.Source, tag, receipt)
			if err != nil {
				return err
			}
			pub.Tag, pub.Receipt = tag, receipt
		}
		access, err = reserveRegistryAccess(ctx, tx, pub.Org, pub.App)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE app_registry_access SET build_job_id=$2 WHERE access_id=$1", access.ID, job.ID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE app_managed_deployments SET reason='publishing_image',updated_at=clock_timestamp() WHERE operation_id=$1", op.ID)
		return err
	})
	return pub, access, err
}

// RecordBuildPublication is called by the trusted publisher after exact registry
// readback. The receipt commits independently of revision creation or quota.
func (s *Store) RecordBuildPublication(ctx context.Context, request BuildPublicationRequest) (BuildPublication, error) {
	return s.buildPublicationTx(ctx, request, func(tx pgx.Tx, op managedDeployment, job BuildJob, pub *BuildPublication) error {
		if pub.Tag == "" {
			return ErrStateConflict
		}
		err := tx.QueryRow(ctx, `
UPDATE app_build_publications SET published_at=COALESCE(published_at,clock_timestamp())
WHERE job_id=$1 RETURNING published_at`, job.ID).Scan(&pub.PublishedAt)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE app_managed_deployments SET reason='image_published',updated_at=clock_timestamp() WHERE operation_id=$1", op.ID)
		return err
	})
}

func (s *Store) FailConflictingBuildPublication(ctx context.Context, request BuildPublicationRequest) error {
	_, err := s.buildPublicationTx(ctx, request, func(tx pgx.Tx, op managedDeployment, _ BuildJob, pub *BuildPublication) error {
		if pub.Tag == "" || pub.PublishedAt != nil {
			return ErrStateConflict
		}
		_, err := finishManagedDeployment(ctx, tx, op, "failed", "registry_tag_conflict", "", false)
		return err
	})
	return err
}

func (s *Store) HandoffBuildPublication(ctx context.Context, request BuildPublicationRequest) (BuildPublication, error) {
	return s.buildPublicationTx(ctx, request, func(tx pgx.Tx, op managedDeployment, job BuildJob, pub *BuildPublication) error {
		if pub.PublishedAt == nil {
			return ErrStateConflict
		}
		var raw json.RawMessage
		var refs []string
		var hosted bool
		if err := tx.QueryRow(ctx, "SELECT spec,secret_versions,COALESCE((to_jsonb(app_build_sources)->>'hosted')::boolean,false) FROM app_build_sources WHERE operation_id=$1", op.ID).Scan(&raw, &refs, &hosted); err != nil {
			return err
		}
		parse := ParseLocalOrgSpec
		if hosted {
			parse = ParseOrgSpec
		}
		spec, err := parse(op.App, raw)
		if err != nil {
			return err
		}
		image := pub.image()
		if err := image.ValidateFor(image.Reference); err != nil {
			return err
		}
		spec.Image = image.Reference
		raw, err = json.Marshal(spec)
		if err != nil {
			return err
		}
		digest, err := spec.Digest()
		if err != nil {
			return err
		}
		actor, err := managedDeployActor(ctx, tx, pub.Org, op)
		if err != nil {
			return err
		}
		current, err := lockOrgApp(ctx, tx, pub.Org, op.App)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		// The name advisory lock spans removal of the reservation and creation
		// of the exact revision. A failed handoff rolls back both changes.
		if _, err := tx.Exec(ctx, "DELETE FROM app_build_targets WHERE operation_id=$1", op.ID); err != nil {
			return err
		}
		first := current.State != "active"
		revision, rollout := current.ActiveRevision, ""
		if first || (current.SpecSHA256 == digest && current.ResolvedImage != nil && *current.ResolvedImage == image && slices.Equal(current.SecretVersions, refs)) {
			if err := deployOrgAppTx(ctx, tx, actor, pub.Org, op.App, raw, digest, refs, &image, "", &current); err != nil {
				return err
			}
			revision = current.ActiveRevision
		} else {
			var child OrgDeployment
			if err := stageOrgRevisionTx(ctx, tx, actor, pub.Org, op.App, op.ID, op.requestHash, "", raw, digest, refs, &image, "", &child); err != nil {
				return err
			}
			revision, rollout = child.RevisionID, child.ID
		}
		readiness := 5*time.Minute + time.Duration(spec.Health.StartupTimeoutS)*time.Second
		if spec.Artifacts != nil {
			readiness += 20 * time.Minute
		}
		_, err = tx.Exec(ctx, `
UPDATE app_managed_deployments SET app_id=$2,revision_id=$3,rollout_id=$4,committed=$5,
reason='waiting_for_readiness',updated_at=clock_timestamp(),next_check_at=clock_timestamp(),
deadline=LEAST(deadline,clock_timestamp()+$6::interval) WHERE operation_id=$1`,
			op.ID, current.AppID, revision, rollout, first, pgInterval(readiness))
		pub.RevisionID = revision
		return err
	})
}

// validateLiveBuildAttempt shares the same target, actor and lease checks between
// publication and transfers. An already authenticated guest grant only needs
// to prove its matching attempt still has a live supervisor lease.
func validateLiveBuildAttempt(ctx context.Context, tx pgx.Tx, op managedDeployment, job BuildJob, archived bool, attempt BuildExecution, leaseHash string) error {
	if archived || op.State != "running" || op.expired || op.RevisionID != "" ||
		job.State != "leased" || attempt.State != "running" {
		return ErrStateConflict
	}
	var live bool
	if err := tx.QueryRow(ctx, `
SELECT ($2='' OR lease_hash=$2) AND lease_until>clock_timestamp() AND deadline>clock_timestamp()
FROM app_build_jobs WHERE job_id=$1`, job.ID, leaseHash).Scan(&live); err != nil {
		return err
	}
	if !live {
		return ErrStateConflict
	}
	matches, err := buildTargetMatches(ctx, tx, job.Organization, op.ID)
	if err != nil {
		return err
	}
	if !matches {
		return ErrStateConflict
	}
	if _, err := managedDeployActor(ctx, tx, job.Organization, op); err != nil {
		return err
	}
	return nil
}
