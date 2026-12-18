package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

const (
	OrgReadApps    = "apps:read"
	OrgReadLogs    = "logs:read"
	OrgReadUsage   = "usage:read"
	OrgWriteDeploy = "deploy:write"
	OrgBindSecrets = "secrets:bind"
	orgManage      = "manage"
	orgArchive     = "archive"
	orgRevokeKey   = "revoke_key"
)

var ErrOrgConflict = errors.New("appdir: organization resource conflict")

type Organization struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Role  string `json:"role"`
	State string `json:"state"`
}

type OrgMember struct {
	Subject string `json:"subject"`
	Email   string `json:"email"`
	Role    string `json:"role"`
}

type orgActor struct {
	kind, id, email, org, role, app string
	scopes                          []string
	issuer, providerSubject         string
	legacyAppsRead                  bool
}

func newOrgID(prefix string) string {
	var data [32]byte
	_, _ = rand.Read(data[:])
	return prefix + hex.EncodeToString(data[:])
}

func (a orgActor) allowed(permission string) bool {
	if a.kind == "service_key" {
		return slices.Contains(a.scopes, permission) ||
			(a.legacyAppsRead && (permission == OrgReadLogs || permission == OrgReadUsage))
	}
	if permission == orgArchive {
		return a.role == "owner"
	}
	if a.role == "owner" || a.role == "admin" {
		return true
	}
	return permission == OrgReadApps || permission == OrgReadLogs || permission == OrgReadUsage ||
		(a.role == "developer" && (permission == OrgWriteDeploy || permission == OrgInvokeModels || permission == orgTryApp || permission == orgRevokeTryKey))
}

func (a orgActor) scopedApp(app string) (string, error) {
	if a.app == "" {
		return app, nil
	}
	if app != "" && app != a.app {
		return "", ErrNotFound
	}
	return a.app, nil
}

func canInvite(inviter, role string) bool {
	return (inviter == "owner" && role == "admin") ||
		((inviter == "owner" || inviter == "admin") && (role == "developer" || role == "viewer"))
}

func lookupOrgActor(ctx context.Context, tx interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, token string,
) (orgActor, error) {
	var actor orgActor
	var err error
	switch {
	case len(token) == 68 && strings.HasPrefix(token, "usr_"):
		actor.kind = "human"
		err = tx.QueryRow(ctx, `
SELECT u.subject, u.email FROM app_local_human_sessions s
JOIN app_local_identities u ON u.subject=s.subject
WHERE s.token_hash=$1 AND s.expires_at>clock_timestamp()`, hashKey(token)).Scan(&actor.id, &actor.email)
	case len(token) == 68 && strings.HasPrefix(token, "hss_"):
		actor.kind = "human"
		// A used CLI session renews its idle window, at most hourly and never past its cap.
		err = tx.QueryRow(ctx, `
WITH renewed AS (
  UPDATE app_hosted_human_sessions
  SET expires_at=LEAST(clock_timestamp()+$2::interval, absolute_expires_at), last_used_at=clock_timestamp()
  WHERE token_hash=$1 AND kind='cli' AND expires_at>clock_timestamp()
    AND expires_at<LEAST(clock_timestamp()+$2::interval-$3::interval, absolute_expires_at)
  RETURNING token_hash)
SELECT u.subject,u.email,u.oidc_issuer,u.oidc_subject FROM app_hosted_human_sessions s
JOIN app_local_identities u ON u.subject=s.subject
WHERE s.token_hash=$1 AND s.expires_at>clock_timestamp()`, hashKey(token), pgInterval(CLIIdle), pgInterval(cliRenewAfter)).
			Scan(&actor.id, &actor.email, &actor.issuer, &actor.providerSubject)
	case (len(token) == 68 && strings.HasPrefix(token, "svc_")) || (len(token) == 73 && strings.HasPrefix(token, "svc_test_")):
		actor.kind = "service_key"
		err = tx.QueryRow(ctx, `
SELECT key_id,org_id,scopes,COALESCE(app,''),legacy_apps_read AND 'apps:read'=ANY(scopes) FROM app_org_service_keys
WHERE token_hash=$1 AND revoked_at IS NULL AND expires_at>clock_timestamp()`, hashKey(token)).
			Scan(&actor.id, &actor.org, &actor.scopes, &actor.app, &actor.legacyAppsRead)
	default:
		return orgActor{}, ErrUnauthorized
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return orgActor{}, ErrUnauthorized
	}
	return actor, err
}

// orgTx authorizes and scopes access at the same boundary as the resource operation.
// All control writes to an organization take the same lock before the final credential check.
// The empty permission is reserved for invite redemption, which authenticates a non-member.
func (s *Store) orgTx(ctx context.Context, token, org, permission string, write bool, run func(pgx.Tx, orgActor) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	actor, err := lookupOrgActor(ctx, tx, token)
	if err != nil {
		return err
	}
	if actor.kind == "service_key" && actor.org != org {
		return ErrNotFound
	}
	lock := "FOR SHARE"
	if write {
		lock = "FOR UPDATE"
	}
	var archiving bool
	if err := tx.QueryRow(ctx, "SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1 "+lock, org).Scan(&archiving); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	actor, err = lookupOrgActor(ctx, tx, token)
	if err != nil {
		return err
	}
	if permission == "" {
		if actor.kind != "human" {
			return ErrForbidden
		}
		if archiving {
			return ErrNotFound
		}
	} else {
		if actor.kind == "human" {
			err := tx.QueryRow(ctx, "SELECT role FROM app_org_members WHERE org_id=$1 AND subject=$2", org, actor.id).
				Scan(&actor.role)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
		}
		if !actor.allowed(permission) {
			return ErrForbidden
		}
	}
	if archiving && (write || permission == OrgMintSessions) && permission != orgArchive && permission != orgRevokeKey && permission != orgRevokeTryKey && permission != OrgEndSessions {
		return ErrOrgArchiving
	}
	if err := run(tx, actor); err != nil {
		return err
	}
	if actor.kind == "service_key" {
		if _, err := tx.Exec(ctx, `
UPDATE app_org_service_keys SET last_used_at=clock_timestamp()
WHERE key_id=$1 AND (last_used_at IS NULL OR last_used_at<=clock_timestamp()-interval '1 minute')`, actor.id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// AuthorizeArtifactAccess applies the same organization and app scope as deploy and status.
func (s *Store) AuthorizeArtifactAccess(ctx context.Context, token, org, app string, write bool) error {
	permission := OrgReadApps
	if write {
		permission = OrgWriteDeploy
	}
	return s.orgTx(ctx, token, org, permission, write, func(_ pgx.Tx, actor orgActor) error {
		_, err := actor.scopedApp(app)
		return err
	})
}

// IssueLocalIdentity is called only by the loopback, operator-authenticated API.
func (s *Store) IssueLocalIdentity(ctx context.Context, subject, email string) (string, time.Time, error) {
	if strings.HasPrefix(subject, "oid_") {
		return "", time.Time{}, ErrOrgConflict
	}
	token := newOrgID("usr_")
	var expires time.Time
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", expires, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "INSERT INTO app_local_identities (subject,email) VALUES ($1,$2) ON CONFLICT DO NOTHING", subject, email); err != nil {
		return "", expires, err
	}
	var existing string
	err = tx.QueryRow(ctx, "SELECT email FROM app_local_identities WHERE subject=$1", subject).Scan(&existing)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && existing != email) {
		return "", expires, ErrOrgConflict
	}
	if err != nil {
		return "", expires, err
	}
	if err := tx.QueryRow(ctx, `
INSERT INTO app_local_human_sessions (token_hash,subject,expires_at)
VALUES ($1,$2,now()+interval '8 hours') RETURNING expires_at`, hashKey(token), subject).Scan(&expires); err != nil {
		return "", expires, err
	}
	return token, expires, tx.Commit(ctx)
}

func (s *Store) CreateOrganization(ctx context.Context, token, name string) (Organization, error) {
	return s.createOrganization(ctx, token, name, "", nil, false)
}

// CreateHostedOrganization lets a signed-in human from issuer create an organization: any of
// them when open, otherwise only the listed pilot subjects.
func (s *Store) CreateHostedOrganization(ctx context.Context, token, name, issuer string, pilotSubjects []string, open bool) (Organization, error) {
	return s.createOrganization(ctx, token, name, issuer, pilotSubjects, open)
}

func (s *Store) createOrganization(ctx context.Context, token, name, issuer string, pilotSubjects []string, open bool) (Organization, error) {
	org := Organization{ID: newOrgID("org_"), Name: name, Role: "owner", State: "active"}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Organization{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	actor, err := lookupOrgActor(ctx, tx, token)
	if err != nil {
		return Organization{}, err
	}
	if actor.kind != "human" || actor.issuer != issuer || (issuer != "" && !open && !slices.Contains(pilotSubjects, actor.providerSubject)) {
		return Organization{}, ErrForbidden
	}
	if _, err := tx.Exec(ctx, "INSERT INTO app_tenants (tenant_id) VALUES ($1)", org.ID); err != nil {
		return Organization{}, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO app_organizations (org_id,name) VALUES ($1,$2)", org.ID, name); err != nil {
		return Organization{}, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO app_org_members (org_id,subject,role) VALUES ($1,$2,'owner')", org.ID, actor.id); err != nil {
		return Organization{}, err
	}
	if err := auditOrg(ctx, tx, org.ID, actor, "organization.create", org.ID); err != nil {
		return Organization{}, err
	}
	return org, tx.Commit(ctx)
}

// Legacy array calls refuse incomplete results. Updated clients use cursor pages.
func (s *Store) Organizations(ctx context.Context, token string) ([]Organization, error) {
	p, err := s.OrganizationsPage(ctx, token, "")
	if err == nil && p.NextCursor != "" {
		err = ErrListRequiresPaging
	}
	return p.Organizations, err
}
func (s *Store) OrgMembers(ctx context.Context, token, org string) ([]OrgMember, error) {
	p, err := s.OrgMembersPage(ctx, token, org, "")
	if err == nil && p.NextCursor != "" {
		err = ErrListRequiresPaging
	}
	return p.Members, err
}

func (s *Store) RenameOrganization(ctx context.Context, token, org, name string) (Organization, error) {
	var result Organization
	err := s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		if actor.role != "owner" {
			return ErrForbidden
		}
		result = Organization{ID: org, Name: name, Role: actor.role, State: "active"}
		if _, err := tx.Exec(ctx, "UPDATE app_organizations SET name=$2 WHERE org_id=$1", org, name); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "organization.rename", org)
	})
	return result, err
}

func (s *Store) SetOrgMemberRole(ctx context.Context, token, org, subject, role string) error {
	return s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		if !canInvite(actor.role, role) {
			return ErrForbidden
		}
		if err := authorizeOrgMemberChange(ctx, tx, actor, org, subject); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE app_org_members SET role=$3 WHERE org_id=$1 AND subject=$2", org, subject, role); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "membership.role_change", subject)
	})
}

func (s *Store) RemoveOrgMember(ctx context.Context, token, org, subject string) error {
	return s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		if err := authorizeOrgMemberChange(ctx, tx, actor, org, subject); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM app_org_members WHERE org_id=$1 AND subject=$2", org, subject); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "membership.remove", subject)
	})
}

func authorizeOrgMemberChange(ctx context.Context, tx pgx.Tx, actor orgActor, org, subject string) error {
	var currentRole string
	err := tx.QueryRow(ctx, "SELECT role FROM app_org_members WHERE org_id=$1 AND subject=$2", org, subject).Scan(&currentRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !canInvite(actor.role, currentRole) {
		return ErrForbidden
	}
	return nil
}

// TransferOrgOwnership promotes an existing member and demotes the transferring owner in
// the same write transaction. Role changes and removals serialize on the same organization row.
func (s *Store) TransferOrgOwnership(ctx context.Context, token, org, subject string) error {
	return s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		if actor.role != "owner" {
			return ErrForbidden
		}
		if subject == actor.id {
			return ErrOrgConflict
		}
		tag, err := tx.Exec(ctx, "UPDATE app_org_members SET role='owner' WHERE org_id=$1 AND subject=$2", org, subject)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, "UPDATE app_org_members SET role='admin' WHERE org_id=$1 AND subject=$2", org, actor.id); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "organization.transfer_ownership", subject)
	})
}

type OrgSecretVersion struct {
	ID        string    `json:"id"`
	App       string    `json:"app"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// CreateOrgSecretVersion authorizes the write before calling the value sealer.
// The callback receives the exact version identity that must be bound to the ciphertext.
func (s *Store) CreateOrgSecretVersion(ctx context.Context, token, org, app, name string, seal func(OrgSecretVersion) ([]byte, error)) (OrgSecretVersion, error) {
	version := OrgSecretVersion{ID: newOrgID("sv_"), App: app, Name: name}
	err := s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		sealed, err := seal(version)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
INSERT INTO app_org_secret_versions (version_id,org_id,app,name,sealed)
VALUES ($1,$2,$3,$4,$5) RETURNING created_at`, version.ID, org, app, name, sealed).Scan(&version.CreatedAt); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "secret_version.create", version.ID)
	})
	return version, err
}

// DisableOrgSecretVersion blocks subsequent launch authorization for this immutable version.
func (s *Store) DisableOrgSecretVersion(ctx context.Context, token, org, app, id string) error {
	return s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_org_secret_versions SET disabled_at=clock_timestamp()
WHERE org_id=$1 AND app=$2 AND version_id=$3 AND disabled_at IS NULL`, org, app, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 0 {
			return auditOrg(ctx, tx, org, actor, "secret_version.disable", id)
		}
		var disabled bool
		err = tx.QueryRow(ctx, `
SELECT EXISTS(SELECT 1 FROM app_org_secret_versions WHERE org_id=$1 AND app=$2 AND version_id=$3 AND disabled_at IS NOT NULL)`, org, app, id).Scan(&disabled)
		if err == nil && !disabled {
			return ErrNotFound
		}
		return err
	})
}

type OrgAppStatus struct {
	App              string `json:"app"`
	Version          int64  `json:"version"`
	SpecSHA256       string `json:"spec_sha256"`
	State            string `json:"state"`
	ActiveRevision   string `json:"active_revision_id"`
	DesiredRevision  string `json:"desired_revision_id"`
	AdmissionMode    string `json:"admission_mode"`
	TrafficPhase     string `json:"traffic_phase"`
	OpenSessions     int    `json:"open_sessions"`
	ReadyReplicas    int    `json:"ready_replicas"`
	StartingReplicas int    `json:"starting_replicas"`
	AvailableSlots   int    `json:"available_slots"`
	SessionPath      string `json:"session_path"`
	// AppID names this incarnation of the app; a recreated name gets a new one (ADR-121).
	AppID string `json:"app_id,omitempty"`
	// Spec summarizes the serving revision's spec.
	Spec       *AppSpecSummary `json:"spec_summary,omitempty"`
	activeSpec []byte
}

// AppSpecSummary is the part of the serving spec a status screen shows.
type AppSpecSummary struct {
	Protocol           string      `json:"protocol"`
	Recycle            string      `json:"recycle"`
	SessionsPerReplica int         `json:"sessions_per_replica"`
	MinWarm            int         `json:"min_warm"`
	MaxReplicas        int         `json:"max_replicas"`
	GPU                appspec.GPU `json:"gpu"`
	// RealtimeAdapter is session.realtime_adapter: the app answers on /v1/realtime by its
	// name, so the console's Test tab offers the realtime playground (Plan 39 R5).
	RealtimeAdapter string `json:"realtime_adapter,omitempty"`
}

type OrgApp struct {
	OrgAppStatus
	SecretVersions []string               `json:"secret_versions"`
	ResolvedImage  *appspec.ResolvedImage `json:"resolved_image,omitempty"`
	Runtime        *OrgAppRuntime         `json:"runtime,omitempty"`
}

func (s *Store) DeployOrgApp(ctx context.Context, token, org, app string, spec json.RawMessage, digest string, refs []string) (OrgApp, error) {
	return s.DeployOrgAppWithImageProof(ctx, token, org, app, spec, digest, refs, nil)
}

func (s *Store) DeployOrgAppWithImageProof(ctx context.Context, token, org, app string, spec json.RawMessage, digest string, refs []string, proof *appspec.ImageProof) (OrgApp, error) {
	image, err := resolveOrgImage(app, spec, digest, proof)
	if err != nil {
		return OrgApp{}, err
	}
	var result OrgApp
	err = s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		// After authorisation, so only the org's deployers learn the fleet's driver facts.
		imageCUDA, err := s.checkImageCUDA(app, spec, proof)
		if err != nil {
			return err
		}
		return deployOrgAppTx(ctx, tx, actor, org, app, spec, digest, refs, image, imageCUDA, &result)
	})
	return result, err
}

// deployOrgAppTx applies the existing initial/identical release transaction.
func deployOrgAppTx(ctx context.Context, tx pgx.Tx, actor orgActor, org, app string, spec json.RawMessage, digest string, refs []string, image *appspec.ResolvedImage, imageCUDA string, result *OrgApp) error {
	if err := refuseReservedBuildTarget(ctx, tx, app); err != nil {
		return err
	}
	// Retire any remaining settings before checking the new incarnation's secret references.
	if err := reclaimDeletedName(ctx, tx, org, app); err != nil {
		return err
	}
	if err := authorizeOrgDeployment(ctx, tx, actor, org, app, refs); err != nil {
		return err
	}
	if err := validateRevisionSecrets(ctx, tx, org, app, refs); err != nil {
		if errors.Is(err, ErrRevisionSecretsUnavailable) {
			return ErrNotFound
		}
		return err
	}
	current, err := readOrgApp(ctx, tx, org, app)
	if err == nil {
		if current.State != "active" || current.SpecSHA256 != digest || !slices.Equal(current.SecretVersions, refs) ||
			(image != nil && (current.ResolvedImage == nil || *current.ResolvedImage != *image)) {
			return ErrOrgStageRequired
		}
		// Deploying the identical release again is the owner's request for another try: it
		// lifts a failed start-up of the active revision (ADR-144).
		if cleared, err := clearStartGuardOnRedeploy(ctx, tx, org, app); err != nil {
			return err
		} else if cleared {
			if err := auditOrg(ctx, tx, org, actor, "deployment.start_retry", current.ActiveRevision); err != nil {
				return err
			}
		}
		*result = current
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	rec, err := deployAppTx(ctx, tx, org, app, spec, digest, nil)
	if errors.Is(err, ErrForbidden) {
		return ErrOrgConflict
	}
	if err != nil {
		return err
	}
	if _, err := openIncarnation(ctx, tx, org, app); err != nil {
		return err
	}
	revision, err := insertOrgRevision(ctx, tx, org, app, spec, digest, refs, image, imageCUDA)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO app_org_revision_state (org_id,app,active_revision_id,desired_revision_id) VALUES ($1,$2,$3,$3)`,
		org, app, revision.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO app_org_secret_bindings (org_id,app,version_id)
SELECT $1,$2,unnest($3::text[])`, org, app, refs); err != nil {
		return err
	}
	*result, err = readOrgApp(ctx, tx, org, rec.App)
	if err != nil {
		return err
	}
	return auditOrg(ctx, tx, org, actor, "app.deploy", app)
}

func (s *Store) OrgApp(ctx context.Context, token, org, app string) (OrgApp, error) {
	return s.orgApp(ctx, token, org, app, false)
}

func (s *Store) OrgAppRuntimeStatus(ctx context.Context, token, org, app string) (OrgApp, error) {
	return s.orgApp(ctx, token, org, app, true)
}

func (s *Store) orgApp(ctx context.Context, token, org, app string, includeRuntime bool) (OrgApp, error) {
	var result OrgApp
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, actor orgActor) error {
		app, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		result, err = readOrgApp(ctx, tx, org, app)
		if err == nil && includeRuntime {
			result.Runtime, err = readOrgAppRuntime(ctx, tx, org, app)
			// A replica may already have stopped while its provider allocation
			// is still being cleaned up. Suspension remains pending in that case.
			if err == nil && result.TrafficPhase == "suspended" && len(result.Runtime.Allocations) > 0 {
				result.TrafficPhase = "cleanup_pending"
			}
		}
		return err
	})
	return result, err
}
