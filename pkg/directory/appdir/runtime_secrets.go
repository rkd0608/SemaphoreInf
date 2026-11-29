package appdir

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appsecret"
)

type sealedReplicaSecret struct {
	Organization, App, Name, Version string
	Sealed                           []byte
}

// replicaSecretVersions authorizes delivery from the exact starting or recycling revision.
// The database snapshot selects both the current claim and its enabled, app-bound versions.
func (d LocalRolloutDirectory) replicaSecretVersions(ctx context.Context, member Member, replica string) ([]sealedReplicaSecret, error) {
	var values []sealedReplicaSecret
	err := d.inTx(ctx, member, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT v.org_id,v.app,cardinality(v.secret_versions),sv.version_id,sv.name,sv.sealed
FROM app_replicas r
JOIN app_org_revisions v ON v.revision_id=r.org_revision_id AND v.app=r.app
JOIN app_org_revision_state s ON s.org_id=v.org_id AND s.app=v.app
JOIN app_registry g ON g.tenant_id=v.org_id AND g.app=v.app
LEFT JOIN app_org_secret_versions sv ON sv.org_id=v.org_id AND sv.app=v.app
 AND sv.version_id=ANY(v.secret_versions) AND sv.disabled_at IS NULL
WHERE r.replica_id=$1 AND r.agent_id=$2 AND r.agent_epoch=$3 AND r.app=$4
 AND r.state IN ('starting','recycling') AND v.resolved_image IS NOT NULL
 AND v.revision_id IN (s.active_revision_id,s.desired_revision_id)
 AND g.state='active' AND s.admission_mode<>'suspended'
ORDER BY sv.name,sv.version_id`, replica, member.ID, member.Epoch, d.App)
		if err != nil {
			return err
		}
		values, err = collectSealedSecrets(rows)
		return err
	})
	if err != nil {
		return nil, err
	}
	return values, nil
}

// collectSealedSecrets requires every pinned version to be present, enabled and uniquely named.
func collectSealedSecrets(rows pgx.Rows) ([]sealedReplicaSecret, error) {
	defer rows.Close()
	var values []sealedReplicaSecret
	expected := -1
	for rows.Next() {
		var v sealedReplicaSecret
		var version, name *string
		if err := rows.Scan(&v.Organization, &v.App, &expected, &version, &name, &v.Sealed); err != nil {
			return nil, err
		}
		if version != nil && name != nil {
			v.Version, v.Name = *version, *name
			if len(values) > 0 && values[len(values)-1].Name == v.Name {
				return nil, ErrRevisionSecretsUnavailable
			}
			values = append(values, v)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if expected != len(values) {
		return nil, ErrRevisionSecretsUnavailable
	}
	return values, nil
}

func openSealedSecrets(ctx context.Context, sealed []sealedReplicaSecret, opener appsecret.VersionSealer) ([]appsecret.RuntimeSecret, error) {
	values := make([]appsecret.RuntimeSecret, 0, len(sealed))
	for _, item := range sealed {
		id := appsecret.VersionID{Organization: item.Organization, App: item.App, Name: item.Name, Version: item.Version}
		value, err := opener.Open(ctx, id, item.Sealed)
		if err != nil {
			appsecret.ClearRuntimeSecrets(values)
			return nil, err
		}
		values = append(values, appsecret.RuntimeSecret{Name: item.Name, Value: value})
	}
	return values, nil
}

// ReplicaRuntimeSecrets is called by the control plane for a prepared worker's epoch
// credential. It authorizes delivery only to the current epoch's own replica while it is
// starting or recycling, carrying the allocation's exact running revision, and opens the
// pinned enabled versions with the control plane's organization secret sealer (KMS when
// configured, CORE-02e).
func (d PreparedWorkerDirectory) ReplicaRuntimeSecrets(ctx context.Context, m Member, replica string, opener appsecret.VersionSealer) ([]appsecret.RuntimeSecret, error) {
	var sealed []sealedReplicaSecret
	err := d.allocationTx(ctx, m, func(tx pgx.Tx, a workerAllocation) error {
		rows, err := tx.Query(ctx, `
SELECT v.org_id,v.app,cardinality(v.secret_versions),sv.version_id,sv.name,sv.sealed
FROM app_replicas r
JOIN app_org_revisions v ON v.revision_id=r.org_revision_id AND v.app=r.app
LEFT JOIN app_org_secret_versions sv ON sv.org_id=v.org_id AND sv.app=v.app
 AND sv.version_id=ANY(v.secret_versions) AND sv.disabled_at IS NULL
WHERE r.replica_id=$1 AND r.agent_id=$2 AND r.agent_epoch=$3 AND r.app=$4 AND r.org_revision_id=$5
 AND r.spec_sha256=$6 AND v.org_id=$7 AND r.state IN ('starting','recycling')
ORDER BY sv.name,sv.version_id`, replica, m.ID, m.Epoch, a.App, a.Revision, a.SpecSHA256, a.Organization)
		if err != nil {
			return err
		}
		sealed, err = collectSealedSecrets(rows)
		if err == nil && len(sealed) == 0 {
			// A revision without pinned secrets has nothing to deliver. A replica that is not
			// this epoch's starting replica matched no row and was refused above.
			return ErrStateConflict
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return openSealedSecrets(ctx, sealed, opener)
}

// LoadReplicaRuntimeSecrets is used by the local trusted worker with its separate decryption key.
func (d LocalRolloutDirectory) LoadReplicaRuntimeSecrets(ctx context.Context, member Member, replica string, key []byte) ([]appsecret.RuntimeSecret, error) {
	sealed, err := d.replicaSecretVersions(ctx, member, replica)
	if err != nil {
		return nil, err
	}
	return openSealedSecrets(ctx, sealed, appsecret.StaticSealer{Key: key})
}
