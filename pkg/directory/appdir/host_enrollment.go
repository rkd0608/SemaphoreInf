package appdir

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const HostTokenPrefix = "ht_"

var hostDigestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// HostInventory is signed along with the challenge. The trusted boot image must
// run the pinned agent/preflight; a self-reported digest never replaces provider
// boot-image verification at the API verifier boundary.
type HostInventory struct {
	LaunchConfigSHA256   string         `json:"launch_config_sha256"`
	GPUType              string         `json:"gpu_type"`
	AgentSHA256          string         `json:"agent_sha256"`
	RuntimeProfileSHA256 string         `json:"runtime_profile_sha256"`
	Resources            HostResources  `json:"resources"`
	Devices              []string       `json:"devices"`
	IdleMemoryMiB        map[string]int `json:"idle_memory_mib"`
	// Topology is the set readiness a multi-GPU host's preflight measured (Plan 38 M2). It is
	// required when the host has more than one GPU and absent otherwise, so one-GPU inventory
	// digests are unchanged.
	Topology *HostGPUTopology `json:"gpu_topology,omitempty"`
}

// HostGPUTopology records how a host's GPU set is connected, from its preflight: the
// interconnect the runtime profile pinned, the GPU UUIDs in nvidia-smi index order (the order
// of the link matrix's rows and columns), the GPU-by-GPU link matrix (nvidia-smi topo -m) and
// the measured all-reduce bus bandwidth in GB/s.
type HostGPUTopology struct {
	Interconnect     string     `json:"interconnect"`
	Order            []string   `json:"order"`
	Links            [][]string `json:"links"`
	AllReduceBusGBps float64    `json:"all_reduce_bus_gbps"`
}

var (
	topologyCell = regexp.MustCompile(`^[A-Za-z0-9#]{1,8}$`)
	nvlinkLink   = regexp.MustCompile(`^NV[0-9]{1,2}$`)
)

func (t *HostGPUTopology) validate(devices []string) error {
	gpus := len(devices)
	if gpus <= 1 {
		if t != nil {
			return ErrInvalid
		}
		return nil
	}
	if t == nil || (t.Interconnect != "nvswitch" && t.Interconnect != "pcie") || !(t.AllReduceBusGBps > 0 && t.AllReduceBusGBps < 10000) || len(t.Links) != gpus {
		return ErrInvalid
	}
	order := slices.Clone(t.Order)
	slices.Sort(order)
	if !slices.Equal(order, devices) {
		return ErrInvalid
	}
	for i, row := range t.Links {
		if len(row) != gpus || row[i] != "X" {
			return ErrInvalid
		}
		for j, cell := range row {
			if i == j {
				continue
			}
			if !topologyCell.MatchString(cell) || (t.Interconnect == "nvswitch" && !nvlinkLink.MatchString(cell)) {
				return ErrInvalid
			}
		}
	}
	return nil
}

func (i HostInventory) Digest() string { return hostDigest(i) }
func (i HostInventory) validate(spec HostSpec) error {
	if !hostDigestPattern.MatchString(spec.LaunchConfigSHA256) || i.LaunchConfigSHA256 != spec.LaunchConfigSHA256 {
		return ErrInvalid
	}
	if i.GPUType != spec.GPUType {
		return ErrInvalid
	}
	if !hostDigestPattern.MatchString(spec.AgentSHA256) || i.AgentSHA256 != spec.AgentSHA256 || !i.Resources.valid() || i.Resources.CPUMilli < spec.Resources.CPUMilli || i.Resources.MemoryBytes < spec.Resources.MemoryBytes || i.Resources.DiskBytes < spec.Resources.DiskBytes || len(i.Devices) != spec.GPUs {
		return ErrInvalid
	}
	if spec.GPUs > 0 && (!hostDigestPattern.MatchString(spec.RuntimeProfileSHA256) || i.RuntimeProfileSHA256 != spec.RuntimeProfileSHA256) {
		return ErrInvalid
	}
	seen := map[string]bool{}
	if len(i.IdleMemoryMiB) != len(i.Devices) {
		return ErrInvalid
	}
	for _, d := range i.Devices {
		k := strings.ToLower(d)
		if !hostGPUUUID.MatchString(d) || seen[k] {
			return ErrInvalid
		}
		seen[k] = true
		if used, ok := i.IdleMemoryMiB[d]; !ok || used < 0 || used > 1<<30 {
			return ErrInvalid
		}
	}
	if !slices.IsSorted(i.Devices) {
		return ErrInvalid
	}
	return i.Topology.validate(i.Devices)
}

type HostChallenge struct {
	Host            string    `json:"host_id"`
	HostEpoch       int64     `json:"host_epoch"`
	AgentEpoch      int64     `json:"agent_epoch"`
	Ref             string    `json:"provider_ref"`
	Profile         string    `json:"profile"`
	Placement       string    `json:"placement"`
	PublicKey       string    `json:"public_key"`
	InventorySHA256 string    `json:"inventory_sha256"`
	Nonce           string    `json:"nonce"`
	ExpiresAt       time.Time `json:"expires_at"`
}

func (q HostChallenge) Binding() []byte {
	epoch := q.AgentEpoch
	if q.Nonce == "" {
		epoch = 0
	}
	return []byte("sema-host-enrollment-v1\x00" + q.Host + "\x00" + fmt.Sprint(q.HostEpoch) + "\x00" + fmt.Sprint(epoch) + "\x00" + q.Ref + "\x00" + q.Profile + "\x00" + q.Placement + "\x00" + q.PublicKey + "\x00" + q.InventorySHA256 + "\x00" + q.Nonce)
}

// HostIdentity must be returned by an exact-profile provider observer after
// independent boot-image, project, network and machine-shape inspection.
type HostIdentity struct{ Ref, Profile, Placement, PrivateHost string }
type HostCredential struct {
	Member      Member `json:"member"`
	HostEpoch   int64  `json:"host_epoch"`
	Token       string `json:"token"`
	PrivateHost string `json:"private_host"`
}

func hostControl(ctx context.Context, tx pgx.Tx, id string) (Member, WorkerHost, error) {
	c := Member{Kind: KindController}
	if err := tx.QueryRow(ctx, `SELECT controller_id,controller_epoch FROM app_worker_hosts WHERE host_id=$1`, id).Scan(&c.ID, &c.Epoch); err != nil {
		return c, WorkerHost{}, err
	}
	if err := live(ctx, tx, c); err != nil {
		return c, WorkerHost{}, err
	}
	if err := hostActor(ctx, tx, c, KindController); err != nil {
		return c, WorkerHost{}, err
	}
	h, err := lockWorkerHost(ctx, tx, c, id)
	return c, h, err
}

func (s *Store) HostClaimTarget(ctx context.Context, id, key string, inventory HostInventory) (HostChallenge, error) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(key)
	if err != nil || len(raw) != ed25519.PublicKeySize || !hostID.MatchString(id) {
		return HostChallenge{}, ErrInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return HostChallenge{}, err
	}
	defer tx.Rollback(ctx)
	_, h, err := hostControl(ctx, tx, id)
	if err != nil {
		return HostChallenge{}, err
	}
	if h.State != "booting" || h.Ref == "" || inventory.validate(h.Spec) != nil {
		return HostChallenge{}, ErrUnauthorized
	}
	var epoch int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT epoch FROM app_members WHERE member_id=$1),0)+1,clock_timestamp()+interval '1 minute'`, id).Scan(&epoch, new(time.Time)); err != nil {
		return HostChallenge{}, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return HostChallenge{}, err
	}
	return HostChallenge{Host: id, HostEpoch: h.Epoch, AgentEpoch: epoch, Ref: h.Ref, Profile: h.Spec.Profile, Placement: h.Spec.Placement, PublicKey: key, InventorySHA256: inventory.Digest(), ExpiresAt: now.Add(time.Minute)}, nil
}

func (s *Store) NewHostChallenge(ctx context.Context, target HostChallenge) (HostChallenge, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return HostChallenge{}, err
	}
	defer tx.Rollback(ctx)
	_, h, err := hostControl(ctx, tx, target.Host)
	if err != nil {
		return HostChallenge{}, err
	}
	if h.State != "booting" || h.Epoch != target.HostEpoch || h.Ref != target.Ref || h.Spec.Profile != target.Profile || h.Spec.Placement != target.Placement || !hostDigestPattern.MatchString(target.InventorySHA256) {
		return HostChallenge{}, ErrStateConflict
	}
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT epoch FROM app_members WHERE member_id=$1),0)+1`, target.Host).Scan(&target.AgentEpoch); err != nil {
		return HostChallenge{}, err
	}
	target.Nonce = newOrgID("hn_")
	err = tx.QueryRow(ctx, `INSERT INTO app_host_enrollment(host_id,host_epoch,provider_ref,public_key,inventory_sha256,challenge,challenge_expires_at,proposed_agent_epoch) VALUES($1,$2,$3,$4,$5,$6,clock_timestamp()+interval '2 minutes',$7) ON CONFLICT(host_id) DO UPDATE SET host_epoch=EXCLUDED.host_epoch,provider_ref=EXCLUDED.provider_ref,public_key=EXCLUDED.public_key,inventory_sha256=EXCLUDED.inventory_sha256,challenge=EXCLUDED.challenge,challenge_expires_at=EXCLUDED.challenge_expires_at,proposed_agent_epoch=EXCLUDED.proposed_agent_epoch,redeemed_at=NULL,host_token_hash=NULL,private_host=NULL RETURNING challenge_expires_at`, target.Host, target.HostEpoch, target.Ref, target.PublicKey, target.InventorySHA256, target.Nonce, target.AgentEpoch).Scan(&target.ExpiresAt)
	if err != nil {
		return HostChallenge{}, err
	}
	return target, tx.Commit(ctx)
}

func (s *Store) ReadHostChallenge(ctx context.Context, id, nonce string) (HostChallenge, error) {
	var q HostChallenge
	q.Host = id
	q.Nonce = nonce
	err := s.pool.QueryRow(ctx, `SELECT e.host_epoch,e.proposed_agent_epoch,e.provider_ref,e.public_key,e.inventory_sha256,e.challenge_expires_at,h.profile,h.placement FROM app_host_enrollment e JOIN app_worker_hosts h ON h.host_id=e.host_id AND h.host_epoch=e.host_epoch WHERE e.host_id=$1 AND e.challenge=$2 AND e.challenge_expires_at>clock_timestamp()`, id, nonce).Scan(&q.HostEpoch, &q.AgentEpoch, &q.Ref, &q.PublicKey, &q.InventorySHA256, &q.ExpiresAt, &q.Profile, &q.Placement)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrUnauthorized
	}
	return q, err
}

func (s *Store) RedeemHostChallenge(ctx context.Context, q HostChallenge, identity HostIdentity, inventory HostInventory, token string, ttl time.Duration) (HostCredential, error) {
	if !validWorkerToken(token, HostTokenPrefix) || ttl < time.Second || ttl > 5*time.Minute || identity.Ref != q.Ref || identity.Profile != q.Profile || identity.Placement != q.Placement || inventory.Digest() != q.InventorySHA256 {
		return HostCredential{}, ErrUnauthorized
	}
	if (WorkerRoute{Host: identity.PrivateHost, IngressPort: 1024}).Validate() != nil {
		return HostCredential{}, ErrUnauthorized
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return HostCredential{}, err
	}
	defer tx.Rollback(ctx)
	_, h, err := hostControl(ctx, tx, q.Host)
	if err != nil {
		return HostCredential{}, err
	}
	if h.Epoch != q.HostEpoch || h.Ref != q.Ref || h.Spec.Profile != q.Profile || inventory.validate(h.Spec) != nil {
		return HostCredential{}, ErrUnauthorized
	}
	var redeemed bool
	var recordedHash *string
	err = tx.QueryRow(ctx, `SELECT redeemed_at IS NOT NULL,host_token_hash FROM app_host_enrollment WHERE host_id=$1 AND host_epoch=$2 AND challenge=$3 AND public_key=$4 AND inventory_sha256=$5 AND proposed_agent_epoch=$6 AND challenge_expires_at>clock_timestamp() FOR UPDATE`, q.Host, q.HostEpoch, q.Nonce, q.PublicKey, q.InventorySHA256, q.AgentEpoch).Scan(&redeemed, &recordedHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return HostCredential{}, ErrUnauthorized
	}
	if err != nil {
		return HostCredential{}, err
	}
	credential := HostCredential{Member: Member{ID: q.Host, Kind: KindHost, Epoch: q.AgentEpoch, TTL: ttl}, HostEpoch: q.HostEpoch, Token: token, PrivateHost: identity.PrivateHost}
	if redeemed {
		if h.State != "ready" || recordedHash == nil || *recordedHash != hashKey(token) || h.AgentEpoch != q.AgentEpoch {
			return HostCredential{}, ErrUnauthorized
		}
		if err := live(ctx, tx, credential.Member); err != nil {
			return HostCredential{}, err
		}
		return credential, tx.Commit(ctx)
	}
	if h.State != "booting" {
		return HostCredential{}, ErrStateConflict
	}
	m, err := joinTx(ctx, tx, KindHost, q.Host, identity.PrivateHost, ttl)
	if err != nil {
		return HostCredential{}, err
	}
	if m.Epoch != q.AgentEpoch {
		return HostCredential{}, ErrFenced
	}
	for _, d := range inventory.Devices {
		if _, err := tx.Exec(ctx, `INSERT INTO app_host_devices(host_id,gpu_uuid) VALUES($1,$2)`, q.Host, d); err != nil {
			return HostCredential{}, err
		}
	}
	reportJSON, _ := json.Marshal(inventory)
	if _, err := tx.Exec(ctx, `UPDATE app_host_enrollment SET redeemed_at=clock_timestamp(),host_token_hash=$2,private_host=$3,inventory=$4 WHERE host_id=$1`, q.Host, hashKey(token), identity.PrivateHost, reportJSON); err != nil {
		return HostCredential{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE app_worker_hosts SET agent_epoch=$2,state='ready',updated_at=now() WHERE host_id=$1`, q.Host, m.Epoch); err != nil {
		return HostCredential{}, err
	}
	credential.Member = m
	return credential, tx.Commit(ctx)
}

func (s *Store) HostForToken(ctx context.Context, token string) (Member, int64, error) {
	if !validWorkerToken(token, HostTokenPrefix) {
		return Member{}, 0, ErrUnauthorized
	}
	m := Member{Kind: KindHost}
	var epoch int64
	err := s.pool.QueryRow(ctx, `SELECT h.host_id,h.agent_epoch,h.host_epoch FROM app_host_enrollment e JOIN app_worker_hosts h ON h.host_id=e.host_id AND h.host_epoch=e.host_epoch JOIN app_members m ON m.member_id=h.host_id AND m.epoch=h.agent_epoch WHERE e.host_token_hash=$1 AND h.state IN ('ready','draining') AND m.kind='host' AND m.expires_at>clock_timestamp()`, hashKey(token)).Scan(&m.ID, &m.Epoch, &epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrUnauthorized
	}
	return m, epoch, err
}
