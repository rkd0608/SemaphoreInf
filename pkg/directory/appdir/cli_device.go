package appdir

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Device sign-in for the CLI through the console (ADR-098, OAuth device authorization).
const (
	// DeviceLoginTTL is how long a code can be approved and redeemed.
	DeviceLoginTTL = 10 * time.Minute
	// DevicePollInterval is the slowest a CLI may poll; faster is refused with slow_down.
	DevicePollInterval = 5 * time.Second
	// approvedGrace lets a CLI redeem an approval made just before expiry on its next poll.
	approvedGrace = time.Minute
	// userCodeAlphabet has no vowels (no words) and no look-alikes (0/O, 1/I/L, 2/Z, 5/S, 8/B).
	userCodeAlphabet = "CDFGHJKMNPQRTVWXY349"
	userCodeLength   = 8
)

// Device poll outcomes.
const (
	DevicePending  = "pending"
	DeviceApproved = "approved"
	DeviceDenied   = "denied"
	DeviceExpired  = "expired"
	DeviceSlowDown = "slow_down"
)

// ErrDeviceCodeTaken means a fresh user code collided with a live one; draw another.
var ErrDeviceCodeTaken = errors.New("appdir: device user code already in use")

// ErrDeviceBusy refuses a new request while too many are open: starting one needs no
// credential, so the table must not grow without bound.
var ErrDeviceBusy = errors.New("appdir: too many open device sign-ins")

// maxOpenDeviceLogins bounds unexpired requests across the deployment.
const maxOpenDeviceLogins = 10000

// NewUserCode draws an 8-character code from the 20-letter alphabet without modulo bias.
func NewUserCode() (string, error) {
	out := make([]byte, 0, userCodeLength)
	buf := make([]byte, 16)
	for len(out) < userCodeLength {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			// 240 is the largest multiple of 20 below 256.
			if b < 240 && len(out) < userCodeLength {
				out = append(out, userCodeAlphabet[int(b)%len(userCodeAlphabet)])
			}
		}
	}
	return string(out), nil
}

// NormalizeUserCode accepts a code as typed or shown (any case, with or without the dash or
// spaces) and returns its stored form.
func NormalizeUserCode(code string) (string, bool) {
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	if len(code) != userCodeLength {
		return "", false
	}
	for _, c := range code {
		if !strings.ContainsRune(userCodeAlphabet, c) {
			return "", false
		}
	}
	return code, true
}

// FormatUserCode shows a stored code as XXXX-XXXX.
func FormatUserCode(code string) string {
	if len(code) != userCodeLength {
		return code
	}
	return code[:4] + "-" + code[4:]
}

// DeviceLogin is a pending request as the approving person sees it.
type DeviceLogin struct {
	UserCode    string    `json:"user_code"`
	Label       string    `json:"label,omitempty"`
	RequestedAt time.Time `json:"requested_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// DevicePoll is what one CLI poll learns.
type DevicePoll struct {
	Status    string
	ExpiresAt time.Time // the issued session's expiry, when approved
}

// StartDeviceLogin records a new request. deviceCode is the CLI's secret polling code; only its
// hash is stored. The label must pass ValidSessionLabel when given.
func (s *Store) StartDeviceLogin(ctx context.Context, scope, deviceCode, userCode, label string) (time.Time, error) {
	if len(deviceCode) < 32 || scope == "" {
		return time.Time{}, errors.New("appdir: invalid device login")
	}
	if _, ok := NormalizeUserCode(userCode); !ok {
		return time.Time{}, errors.New("appdir: invalid device user code")
	}
	if label != "" && !ValidSessionLabel(label) {
		return time.Time{}, ErrInvalidSessionLabel
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Settled or expired requests are kept an hour for diagnosis, then removed.
	if _, err := tx.Exec(ctx, `DELETE FROM app_cli_device_logins WHERE expires_at < clock_timestamp() - interval '1 hour'`); err != nil {
		return time.Time{}, err
	}
	var open int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM app_cli_device_logins WHERE expires_at > clock_timestamp()`).Scan(&open); err != nil {
		return time.Time{}, err
	}
	if open >= maxOpenDeviceLogins {
		return time.Time{}, ErrDeviceBusy
	}
	var expires time.Time
	err = tx.QueryRow(ctx, `
INSERT INTO app_cli_device_logins (device_hash, user_code, client_scope, label, expires_at)
VALUES ($1, $2, $3, NULLIF($4,''), clock_timestamp() + make_interval(secs => $5::float8))
RETURNING expires_at`, hashKey(deviceCode), userCode, scope, label, DeviceLoginTTL.Seconds()).Scan(&expires)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return time.Time{}, ErrDeviceCodeTaken
	}
	if err != nil {
		return time.Time{}, err
	}
	return expires, tx.Commit(ctx)
}

// PendingDeviceLogin shows a still-undecided request to a signed-in person. An unknown,
// expired or decided code is ErrNotFound.
func (s *Store) PendingDeviceLogin(ctx context.Context, scope, credential, userCode string) (DeviceLogin, error) {
	if _, err := sessionSubject(ctx, s.pool, credential); err != nil {
		return DeviceLogin{}, err
	}
	code, ok := NormalizeUserCode(userCode)
	if !ok {
		return DeviceLogin{}, ErrNotFound
	}
	var login DeviceLogin
	err := s.pool.QueryRow(ctx, `
SELECT user_code, COALESCE(label,''), requested_at, expires_at FROM app_cli_device_logins
WHERE user_code=$1 AND client_scope=$2 AND decision IS NULL AND expires_at > clock_timestamp()`,
		code, scope).Scan(&login.UserCode, &login.Label, &login.RequestedAt, &login.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeviceLogin{}, ErrNotFound
	}
	login.UserCode = FormatUserCode(login.UserCode)
	return login, err
}

// DecideDeviceLogin approves or denies a request once, as the signed-in person. Approval binds
// the CLI session it will issue to that person. An unknown, expired or decided code is
// ErrNotFound.
func (s *Store) DecideDeviceLogin(ctx context.Context, scope, credential, userCode string, approve bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	subject, err := sessionSubject(ctx, tx, credential)
	if err != nil {
		return err
	}
	if err := lockHostedIssuance(ctx, tx, subject); err != nil {
		return err
	}
	// Cutoff may have removed the browser credential while the identity lock waited.
	if current, err := sessionSubject(ctx, tx, credential); err != nil {
		return err
	} else if current != subject {
		return ErrUnauthorized
	}
	code, ok := NormalizeUserCode(userCode)
	if !ok {
		return ErrNotFound
	}
	decision, bound := DeviceDenied, any(nil)
	if approve {
		decision, bound = DeviceApproved, subject
	}
	tag, err := tx.Exec(ctx, `
UPDATE app_cli_device_logins SET decision=$3, decided_at=clock_timestamp(), subject=$4
WHERE user_code=$1 AND client_scope=$2 AND decision IS NULL AND expires_at > clock_timestamp()`,
		code, scope, decision, bound)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

// PollDeviceLogin answers one CLI poll. An approved request issues the CLI session for
// credential exactly once, in the same transaction that marks the request used. A poll sooner
// than DevicePollInterval after the last one is slow_down and does not count as a poll.
func (s *Store) PollDeviceLogin(ctx context.Context, scope, deviceCode, credential string) (DevicePoll, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return DevicePoll{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Read the subject without a device-row lock so lock order stays identity -> device.
	var lockedSubject string
	err = tx.QueryRow(ctx, `SELECT COALESCE(subject,'') FROM app_cli_device_logins WHERE device_hash=$1 AND client_scope=$2`, hashKey(deviceCode), scope).Scan(&lockedSubject)
	if errors.Is(err, pgx.ErrNoRows) {
		return DevicePoll{Status: DeviceExpired}, nil
	}
	if err != nil {
		return DevicePoll{}, err
	}
	if lockedSubject != "" {
		if err := lockHostedIssuance(ctx, tx, lockedSubject); err != nil {
			return DevicePoll{}, err
		}
	}
	var decision, subject, label string
	var expired, stale, consumed, tooSoon bool
	err = tx.QueryRow(ctx, `
SELECT COALESCE(decision,''), COALESCE(subject,''), COALESCE(label,''), expires_at <= clock_timestamp(),
  expires_at + make_interval(secs => $4::float8) <= clock_timestamp(), consumed_at IS NOT NULL,
  last_poll_at IS NOT NULL AND last_poll_at > clock_timestamp() - make_interval(secs => $3::float8)
FROM app_cli_device_logins WHERE device_hash=$1 AND client_scope=$2 FOR UPDATE`,
		hashKey(deviceCode), scope, DevicePollInterval.Seconds(), approvedGrace.Seconds()).
		Scan(&decision, &subject, &label, &expired, &stale, &consumed, &tooSoon)
	if errors.Is(err, pgx.ErrNoRows) {
		return DevicePoll{Status: DeviceExpired}, nil // unknown is indistinguishable from gone
	}
	if err != nil {
		return DevicePoll{}, err
	}
	switch {
	case consumed || stale || (expired && decision != DeviceApproved):
		return DevicePoll{Status: DeviceExpired}, nil
	case tooSoon:
		return DevicePoll{Status: DeviceSlowDown}, nil
	}
	// Approval can race the initial unlocked read. Let the next poll take its
	// identity lock; never issue from a row observed under the opposite lock order.
	if decision == DeviceApproved && (lockedSubject == "" || subject != lockedSubject) {
		return DevicePoll{Status: DevicePending}, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE app_cli_device_logins SET last_poll_at=clock_timestamp() WHERE device_hash=$1`, hashKey(deviceCode)); err != nil {
		return DevicePoll{}, err
	}
	result := DevicePoll{Status: DevicePending}
	switch decision {
	case DeviceDenied:
		if _, err := tx.Exec(ctx, `UPDATE app_cli_device_logins SET consumed_at=clock_timestamp() WHERE device_hash=$1`, hashKey(deviceCode)); err != nil {
			return DevicePoll{}, err
		}
		result.Status = DeviceDenied
	case DeviceApproved:
		// An approval made in time is redeemed on a poll up to a minute after expiry.
		expires, err := issueHostedSession(ctx, tx, subject, credential, SessionCLI, label)
		if err != nil {
			return DevicePoll{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_cli_device_logins SET consumed_at=clock_timestamp() WHERE device_hash=$1`, hashKey(deviceCode)); err != nil {
			return DevicePoll{}, err
		}
		result = DevicePoll{Status: DeviceApproved, ExpiresAt: expires}
	}
	return result, tx.Commit(ctx)
}
