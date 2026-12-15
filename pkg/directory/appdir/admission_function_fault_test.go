package appdir

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Discard an implicit transaction's result only after observing its idle ReadyForQuery.
// PostgreSQL has committed before that message. Complete wire frames avoid depending on
// arbitrary TCP packet boundaries; no decoded credential values are retained in evidence.
type lostFunctionReply struct {
	net.Conn
	armed, dropped *atomic.Bool
	buffered       []byte
}

func (c *lostFunctionReply) Read(out []byte) (int, error) {
	if len(c.buffered) > 0 {
		n := copy(out, c.buffered)
		c.buffered = c.buffered[n:]
		return n, nil
	}
	if !c.armed.Load() {
		return c.Conn.Read(out)
	}
	var data []byte
	offset := 0
	admitted := false
	for {
		block := make([]byte, 4096)
		n, err := c.Conn.Read(block)
		data = append(data, block[:n]...)
		for len(data)-offset >= 5 {
			size := int(binary.BigEndian.Uint32(data[offset+1 : offset+5]))
			if size < 4 || size > 1<<20 {
				return 0, io.ErrUnexpectedEOF
			}
			end := offset + 1 + size
			if end > len(data) {
				break
			}
			if data[offset] == 'D' && bytes.Contains(data[offset+5:end], []byte("admitted")) {
				admitted = true
			}
			if data[offset] == 'Z' {
				if admitted && data[end-1] == 'I' && c.armed.CompareAndSwap(true, false) {
					c.dropped.Store(true)
					_ = c.Conn.Close()
					return 0, io.ErrUnexpectedEOF
				}
				c.buffered = data
				count := copy(out, c.buffered)
				c.buffered = c.buffered[count:]
				return count, nil
			}
			offset = end
		}
		if err != nil {
			return 0, err
		}
	}
}

func TestPgFunctionAdmissionRecoversLostImplicitCommitReply(t *testing.T) {
	f := functionFixture(t)
	ctx := t.Context()
	var armed, dropped atomic.Bool
	cfg := f.s.pool.Config()
	original := cfg.ConnConfig.DialFunc
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := original(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &lostFunctionReply{Conn: c, armed: &armed, dropped: &dropped}, nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := &Store{pool: pool, functionAdmission: true}
	g, err := NewGateway(ctx, GatewayConfig{Store: store, ID: "lost-function-reply", TTL: time.Minute, SessionGrants: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_replicas SET capacity=4 WHERE replica_id=$1`, f.replica); err != nil {
		t.Fatal(err)
	}
	if _, err = g.AcquireGrant(ctx, f.grant(t, ctx), f.app); err != nil {
		t.Fatal(err)
	}
	token := f.grant(t, ctx)
	armed.Store(true)
	lease, err := g.AcquireGrant(ctx, token, f.app)
	if err != nil || !dropped.Load() || lease.SessionID == "" {
		t.Fatal("ambiguous commit not recovered", err, dropped.Load(), lease.SessionID)
	}
	var held, count, grants int
	if err := f.s.pool.QueryRow(ctx, `SELECT held,(SELECT count(*) FROM app_sessions),(SELECT count(*) FROM app_session_grants WHERE session_id=$2) FROM app_replicas WHERE replica_id=$1`, f.replica, lease.SessionID).Scan(&held, &count, &grants); err != nil {
		t.Fatal(err)
	}
	if held != 2 || count != 2 || grants != 1 {
		t.Fatal("duplicate or leaked claim", held, count, grants)
	}
}
