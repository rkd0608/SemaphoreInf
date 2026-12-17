package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

type WorkerChallenge struct {
	Allocation  string    `json:"allocation_id"`
	ProviderRef string    `json:"provider_ref"`
	Nonce       string    `json:"nonce"`
	PublicKey   string    `json:"public_key"`
	ExpiresAt   time.Time `json:"expires_at"`
	// ProfileID comes from the allocation ledger and stays on the server.
	ProfileID string `json:"-"`
}

func (q WorkerChallenge) Binding() []byte {
	return []byte("semaphore-worker-enrollment-v1\x00" + q.Allocation + "\x00" + q.ProviderRef + "\x00" + q.Nonce + "\x00" + q.PublicKey)
}

type WorkerCredential struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	// RouteHost is the address the verifier observed for the worker. A worker behind 1:1 NAT
	// cannot see its public address and advertises this one (ADR-104).
	RouteHost string `json:"route_host,omitempty"`
}

// WorkerRoute is selected by the enrollment verifier from independently checked machine facts
// and the configured ports (ADR-104). It is provider-neutral: Public says the gateway reaches the
// worker on a public address whose ingress admits only the gateways, under the same mutual TLS;
// otherwise the address is inside the platform's private network. A zero value allows existing
// local workers.
type WorkerRoute struct {
	Host        string
	IngressPort int
	ICEUDPPort  int
	Public      bool
}

func (r WorkerRoute) Validate() error {
	ip, err := netip.ParseAddr(r.Host)
	reachable := err == nil && ip.IsPrivate()
	if r.Public {
		reachable = err == nil && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.Is4In6()
	}
	if !reachable || ip.Zone() != "" || ip.String() != r.Host ||
		r.IngressPort < 1 || r.IngressPort > 65535 || r.ICEUDPPort < 0 ||
		r.ICEUDPPort > 65535 || r.ICEUDPPort == r.IngressPort {
		return errors.New("appdir: invalid verified worker route")
	}
	return nil
}

func checkWorkerRoute(profile string, route WorkerRoute) error {
	if route == (WorkerRoute{}) && profile == "" {
		return nil
	}
	if route.Validate() != nil {
		return ErrUnauthorized
	}
	return nil
}

type WorkerArtifactInput struct {
	Allocation     string          `json:"allocation_id"`
	Organization   string          `json:"organization"`
	App            string          `json:"app"`
	Revision       string          `json:"revision"`
	SpecSHA256     string          `json:"spec_sha256"`
	ArtifactSHA256 string          `json:"artifact_sha256"`
	Spec           json.RawMessage `json:"spec"`
	ExpiresAt      time.Time       `json:"expires_at"`
	// Image is the revision's verified image with its placement's pull reference, the one a
	// replica claim carries, so the worker can pull it while its weights download (ADR-150).
	// Only the artifact access read sets it.
	Image *appspec.ResolvedImage `json:"image,omitempty"`
}

type workerAllocation struct {
	WorkerArtifactInput
	ref            string
	profile        string
	image          *appspec.ResolvedImage
	secretVersions []string
}

// lockWorkerAllocation rechecks the same revision binding used by allocation. Organization
// and app locks precede the allocation lock, and the allocation precedes the enrollment row.
func lockWorkerAllocation(ctx context.Context, tx pgx.Tx, id string) (workerAllocation, error) {
	var a workerAllocation
	a.Allocation = id
	err := tx.QueryRow(ctx, `
SELECT org_id,app,org_revision_id,spec_sha256,COALESCE(artifact_sha256,''),provider_ref,profile_id
FROM app_allocations WHERE allocation_id=$1 AND state='running' AND NOT orphan
  AND org_id IS NOT NULL AND org_revision_id IS NOT NULL
  AND provider_ref IS NOT NULL AND provider_ref<>''`, id).
		Scan(&a.Organization, &a.App, &a.Revision, &a.SpecSHA256, &a.ArtifactSHA256, &a.ref, &a.profile)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	v, err := artifactRevision(ctx, tx, a.Organization, a.App, a.Revision)
	if err != nil {
		return a, err
	}
	if v.SpecSHA256 != a.SpecSHA256 || v.ArtifactSHA256 != a.ArtifactSHA256 {
		return a, ErrStateConflict
	}
	a.Spec, a.image, a.secretVersions = v.Spec, v.Image, v.SecretVersions
	if err := validateRevisionSecrets(ctx, tx, a.Organization, a.App, v.SecretVersions); err != nil {
		return a, err
	}
	var running bool
	err = tx.QueryRow(ctx, `
SELECT state='running' AND NOT orphan AND provider_ref=$2 AND profile_id=$3 AND release_requested_at IS NULL FROM app_allocations
WHERE allocation_id=$1 FOR UPDATE`, id, a.ref, a.profile).Scan(&running)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !running) {
		return a, ErrNotFound
	}
	if err == nil && strings.HasPrefix(a.profile, "hostpool:") {
		err = sharedParentCurrent(ctx, tx, id)
	}
	return a, err
}

func (s *Store) NewWorkerChallenge(ctx context.Context, id, publicKey string) (WorkerChallenge, error) {
	q := WorkerChallenge{Allocation: id, Nonce: newOrgID("wn_"), PublicKey: publicKey}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return q, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, err := lockWorkerAllocation(ctx, tx, id)
	if err != nil {
		return q, err
	}
	if strings.HasPrefix(a.profile, "hostpool:") {
		return q, ErrUnauthorized
	}
	q.ProviderRef = a.ref
	q.ProfileID = a.profile
	err = tx.QueryRow(ctx, `
INSERT INTO app_worker_enrollment (allocation_id,provider_ref,challenge,public_key,challenge_expires_at)
VALUES ($1,$2,$3,$4,clock_timestamp()+interval '2 minutes')
ON CONFLICT (allocation_id) DO UPDATE SET
 provider_ref=EXCLUDED.provider_ref,challenge=EXCLUDED.challenge,public_key=EXCLUDED.public_key,
 challenge_expires_at=EXCLUDED.challenge_expires_at,credential_hash=NULL,credential_expires_at=NULL,
 private_host='',ingress_port=0,ice_udp_port=0,route_public=false,
 artifact_grants_issued_at=NULL,artifact_verified_at=NULL,
 agent_epoch=NULL,agent_token_hash=NULL,artifact_verified_epoch=NULL
WHERE (app_worker_enrollment.credential_expires_at IS NULL AND app_worker_enrollment.challenge_expires_at<=clock_timestamp())
   OR app_worker_enrollment.credential_expires_at<=clock_timestamp()
RETURNING challenge_expires_at`, id, a.ref, q.Nonce, publicKey).Scan(&q.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return q, ErrStateConflict
	}
	if err != nil {
		return q, err
	}
	return q, tx.Commit(ctx)
}

// WorkerClaimTarget is what a self-enrolling worker must prove it is (ADR-091): the
// allocation's recorded provider resource and launch profile, with no nonce. It is read only
// while the allocation may enroll: running, not an orphan, no release requested, and its
// revision and artifact matching the ledger. A claim proof is fresh for one minute.
func (s *Store) WorkerClaimTarget(ctx context.Context, id string) (WorkerChallenge, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return WorkerChallenge{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }() // read only: the row lock ends with the read
	a, err := lockWorkerAllocation(ctx, tx, id)
	if err != nil {
		return WorkerChallenge{}, err
	}
	return WorkerChallenge{
		Allocation: id, ProviderRef: a.ref, ProfileID: a.profile, ExpiresAt: time.Now().Add(time.Minute),
	}, nil
}

func (s *Store) WorkerChallenge(ctx context.Context, id, nonce string) (WorkerChallenge, error) {
	q := WorkerChallenge{Allocation: id, Nonce: nonce}
	err := s.pool.QueryRow(ctx, `
SELECT e.provider_ref,e.public_key,e.challenge_expires_at,a.profile_id
FROM app_worker_enrollment e JOIN app_allocations a ON a.allocation_id=e.allocation_id AND a.provider_ref=e.provider_ref
WHERE e.allocation_id=$1 AND e.challenge=$2 AND e.credential_hash IS NULL AND e.challenge_expires_at>clock_timestamp()
  AND a.state='running' AND NOT a.orphan AND a.release_requested_at IS NULL`,
		id, nonce).Scan(&q.ProviderRef, &q.PublicKey, &q.ExpiresAt, &q.ProfileID)
	if errors.Is(err, pgx.ErrNoRows) {
		return q, ErrUnauthorized
	}
	return q, err
}

// RedeemWorkerChallenge is called by the broker after verifying provider identity and key possession.
func (s *Store) RedeemWorkerChallenge(ctx context.Context, q WorkerChallenge, route WorkerRoute) (WorkerCredential, error) {
	if err := checkWorkerRoute(q.ProfileID, route); err != nil {
		return WorkerCredential{}, err
	}
	credential := WorkerCredential{Token: newOrgID("aw_")}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return credential, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, err := lockWorkerAllocation(ctx, tx, q.Allocation)
	if err != nil {
		return credential, err
	}
	if a.ref != q.ProviderRef || a.profile != q.ProfileID {
		return credential, ErrUnauthorized
	}
	err = tx.QueryRow(ctx, `
UPDATE app_worker_enrollment SET credential_hash=$5,credential_expires_at=clock_timestamp()+interval '20 minutes',
 private_host=$6,ingress_port=$7,ice_udp_port=$8,route_public=$9
WHERE allocation_id=$1 AND provider_ref=$2 AND challenge=$3 AND public_key=$4
  AND credential_hash IS NULL AND challenge_expires_at>clock_timestamp()
RETURNING credential_expires_at`, q.Allocation, q.ProviderRef, q.Nonce, q.PublicKey, hashKey(credential.Token),
		route.Host, route.IngressPort, route.ICEUDPPort, route.Public).Scan(&credential.ExpiresAt)
	credential.RouteHost = route.Host
	if errors.Is(err, pgx.ErrNoRows) {
		return credential, ErrUnauthorized
	}
	if err != nil {
		return credential, err
	}
	return credential, tx.Commit(ctx)
}

func (s *Store) WorkerArtifactAccess(ctx context.Context, id, token string) (WorkerArtifactInput, error) {
	return s.workerArtifact(ctx, id, token, nil, false)
}

func (s *Store) MarkWorkerArtifactGrantsIssued(ctx context.Context, id, token string) error {
	_, err := s.workerArtifact(ctx, id, token, nil, true)
	return err
}

func (s *Store) RecordWorkerArtifactVerification(ctx context.Context, id, token string, result ArtifactPreparationResult) error {
	_, err := s.workerArtifact(ctx, id, token, &result, false)
	return err
}

func (s *Store) workerArtifact(ctx context.Context, id, token string, result *ArtifactPreparationResult, issued bool) (WorkerArtifactInput, error) {
	if len(token) != 67 || token[:3] != "aw_" {
		return WorkerArtifactInput{}, ErrUnauthorized
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return WorkerArtifactInput{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var ref string
	err = tx.QueryRow(ctx, `
SELECT provider_ref FROM app_worker_enrollment
WHERE allocation_id=$1 AND credential_hash=$2 AND credential_expires_at>clock_timestamp()`, id, hashKey(token)).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return WorkerArtifactInput{}, ErrUnauthorized
	}
	if err != nil {
		return WorkerArtifactInput{}, err
	}
	a, err := lockWorkerAllocation(ctx, tx, id)
	if err != nil {
		return WorkerArtifactInput{}, err
	}
	if a.ref != ref {
		return WorkerArtifactInput{}, ErrUnauthorized
	}
	var granted bool
	var epoch *int64
	err = tx.QueryRow(ctx, `
SELECT credential_expires_at,artifact_grants_issued_at IS NOT NULL,agent_epoch FROM app_worker_enrollment
WHERE allocation_id=$1 AND credential_hash=$2 AND credential_expires_at>clock_timestamp() FOR UPDATE`,
		id, hashKey(token)).Scan(&a.ExpiresAt, &granted, &epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return WorkerArtifactInput{}, ErrUnauthorized
	}
	if err != nil {
		return WorkerArtifactInput{}, err
	}
	if result != nil {
		if !granted || epoch == nil || result.SpecSHA256 != a.SpecSHA256 || result.ArtifactSHA256 != a.ArtifactSHA256 {
			return WorkerArtifactInput{}, ErrStateConflict
		}
		// Verification belongs to the joined worker incarnation that will report readiness.
		if err := live(ctx, tx, Member{ID: id, Kind: KindAgent, Epoch: *epoch}); err != nil {
			return WorkerArtifactInput{}, ErrStateConflict
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_worker_enrollment SET artifact_verified_at=COALESCE(artifact_verified_at,clock_timestamp()),
 artifact_verified_epoch=agent_epoch WHERE allocation_id=$1`, id); err != nil {
			return WorkerArtifactInput{}, err
		}
	} else if issued {
		if _, err := tx.Exec(ctx, `UPDATE app_worker_enrollment SET artifact_grants_issued_at=COALESCE(artifact_grants_issued_at,clock_timestamp()) WHERE allocation_id=$1`, id); err != nil {
			return WorkerArtifactInput{}, err
		}
	} else if a.Image, err = deliveredImage(ctx, tx, a); err != nil {
		return WorkerArtifactInput{}, err
	}
	return a.WorkerArtifactInput, tx.Commit(ctx)
}
