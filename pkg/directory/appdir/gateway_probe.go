package appdir

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// IngressDialer supplies the mutual TLS client configuration for one worker identity.
type IngressDialer interface {
	TLSConfig(identity string) *tls.Config
}

// ingressPool is an optional IngressDialer extension: one shared transport per worker
// identity (plan 24 A3). A probe that passes leaves its connection idle for the next session.
type ingressPool interface {
	Transport(identity string) *http.Transport
}

// ingressTransport returns the pooled transport for identity, or a fresh one the caller must
// release with the returned function.
func (g *Gateway) ingressTransport(identity string) (*http.Transport, func()) {
	if pool, ok := g.cfg.Ingress.(ingressPool); ok {
		return pool.Transport(identity), func() {}
	}
	transport := &http.Transport{TLSClientConfig: g.cfg.Ingress.TLSConfig(identity)}
	return transport, transport.CloseIdleConnections
}

const gatewayProbeTimeout = 5 * time.Second

// defaultProbeTick bounds how long a ready replica waits for its gateway path probe. Each tick
// is one indexed directory query per gateway.
const defaultProbeTick = 250 * time.Millisecond

type ingressProbeTarget struct {
	replica, endpoint, identity string
	spec                        appspec.Spec
	generation, epoch           int64
	// listedAt is the directory clock when the probe was chosen. A passing probe chosen before
	// a later suspect mark cannot readmit the replica (ADR-093).
	listedAt time.Time
}

// probeIngress checks each ready replica that has no passing probe at its generation. The
// request carries the exact identity, replica and generation, through the same route a
// session uses, to the app's declared health path.
func (g *Gateway) probeIngress(ctx context.Context, m Member) {
	targets, err := g.cfg.Store.pendingIngressProbes(ctx)
	if err != nil {
		if ctx.Err() == nil {
			g.cfg.Logger.Warn("gateway path probe query failed", "error", err)
		}
		return
	}
	for _, target := range targets {
		reason := g.probeOne(ctx, target)
		native := false
		if reason == "" && target.spec.Probe != nil {
			reason = g.probeNative(ctx, target)
			native = reason == ""
		}
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := g.cfg.Store.recordGatewayPath(write, m, target, reason, native)
		cancel()
		if err != nil && !errors.Is(err, ErrFenced) && ctx.Err() == nil {
			g.cfg.Logger.Warn("gateway path probe result not recorded", "replica", target.replica, "error", err)
		}
	}
}

// probeOne returns "" on success or a fixed failure code.
func (g *Gateway) probeOne(ctx context.Context, target ingressProbeTarget) string {
	u, err := url.Parse(target.endpoint)
	if err != nil || u.Scheme != "https" {
		return "invalid_target"
	}
	u.Path, u.RawQuery = target.spec.Health.Path, ""
	transport, release := g.ingressTransport(target.identity)
	defer release()
	client := &http.Client{
		Transport: transport, Timeout: gatewayProbeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "invalid_target"
	}
	for name, value := range target.headers() {
		req.Header[name] = value
	}
	resp, err := client.Do(req)
	if err != nil {
		var timeout interface{ Timeout() bool }
		if errors.As(err, &timeout) && timeout.Timeout() {
			return "timeout"
		}
		return "unreachable"
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "unhealthy_status"
	}
	return ""
}

func (t ingressProbeTarget) headers() http.Header {
	return http.Header{
		ingress.ReplicaHeader:    {t.replica},
		ingress.GenerationHeader: {strconv.FormatInt(t.generation, 10)},
	}
}

// probeNative sends the spec's declared message over the app's WebSocket path through the
// same mutual TLS route and requires a reply starting with the declared bytes.
func (g *Gateway) probeNative(ctx context.Context, target ingressProbeTarget) string {
	probe := *target.spec.Probe
	u, err := url.Parse(target.endpoint)
	if err != nil || u.Scheme != "https" {
		return "invalid_target"
	}
	u.Scheme, u.Path, u.RawQuery = "wss", target.spec.Path, ""
	ctx, cancel := context.WithTimeout(ctx, time.Duration(probe.TimeoutS)*time.Second)
	defer cancel()
	transport, release := g.ingressTransport(target.identity)
	defer release()
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: transport}, HTTPHeader: target.headers(),
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if ctx.Err() != nil {
			return "native_probe_timeout"
		}
		return "native_probe_unreachable"
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(appspec.MaxNativeProbeBytes * 16)
	kind := websocket.MessageBinary
	if probe.Text {
		kind = websocket.MessageText
	}
	if err := conn.Write(ctx, kind, probe.Send); err != nil {
		return "native_probe_unreachable"
	}
	got, data, err := conn.Read(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return "native_probe_timeout"
		}
		return "native_probe_unreachable"
	}
	if got != kind || !bytes.HasPrefix(data, probe.Expect) {
		return "native_probe_mismatch"
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
	return ""
}

// pendingIngressProbes lists ready replicas of live agents without a probe at their
// generation, retrying a failed probe at most once per second.
func (s *Store) pendingIngressProbes(ctx context.Context) ([]ingressProbeTarget, error) {
	rows, err := s.pool.Query(ctx, `
SELECT r.replica_id,r.endpoint,r.ingress_identity,v.spec,r.generation,r.agent_epoch,clock_timestamp()
FROM app_replicas r
JOIN app_org_revisions v ON v.revision_id=r.org_revision_id AND v.app=r.app
JOIN app_members ag ON ag.member_id=r.agent_id AND ag.epoch=r.agent_epoch AND ag.expires_at>clock_timestamp()
WHERE r.state='ready' AND r.ingress_identity IS NOT NULL
  AND r.gateway_path_generation IS DISTINCT FROM r.generation
  AND (r.gateway_path_checked_at IS NULL OR r.gateway_path_checked_at<clock_timestamp()-interval '1 second')
ORDER BY r.updated_at,r.replica_id LIMIT 8`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ingressProbeTarget
	for rows.Next() {
		var t ingressProbeTarget
		var raw []byte
		if err := rows.Scan(&t.replica, &t.endpoint, &t.identity, &raw, &t.generation, &t.epoch, &t.listedAt); err != nil {
			return nil, err
		}
		if t.spec, err = appspec.Parse(raw); err != nil {
			continue // an unparseable revision is never probed into admission
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// recordGatewayPath stores the result only for the exact replica generation, epoch and
// identity that was probed, and only while this gateway's lease is live.
// A declared native probe must pass for admission; its own generation is recorded separately.
// A pass clears a suspect mark only when the probe was chosen after that mark (ADR-093); an
// older pass is recorded as a check without readmitting the replica.
func (s *Store) recordGatewayPath(ctx context.Context, m Member, t ingressProbeTarget, reason string, native bool) error {
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE app_replicas SET gateway_path_checked_at=clock_timestamp(),
 gateway_path_generation=CASE WHEN $5='' AND (suspect_at IS NULL OR suspect_at<$7) THEN generation ELSE gateway_path_generation END,
 native_probe_generation=CASE WHEN $6 AND (suspect_at IS NULL OR suspect_at<$7) THEN generation ELSE native_probe_generation END,
 gateway_path_failure=CASE WHEN $5='' AND suspect_at>=$7 THEN gateway_path_failure ELSE NULLIF($5,'') END,
 suspect_at=CASE WHEN $5='' AND suspect_at<$7 THEN NULL ELSE suspect_at END,
 suspect_reason=CASE WHEN $5='' AND suspect_at<$7 THEN NULL ELSE suspect_reason END
WHERE replica_id=$1 AND generation=$2 AND agent_epoch=$3 AND ingress_identity=$4 AND state='ready'`,
			t.replica, t.generation, t.epoch, t.identity, reason, native, t.listedAt)
		return err
	})
}
