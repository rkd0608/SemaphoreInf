package appapi

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5" //nolint:depguard // private physical-replication fixture
)

// failoverProxy models a stable database endpoint. It closes old TCP connections
// on transition; DNS propagation and silent Linux TCP blackholes remain separate.
type failoverProxy struct {
	mu          sync.Mutex
	target      string
	listener    net.Listener
	connections map[net.Conn]bool
	workers     sync.WaitGroup
	acceptDone  chan struct{}
}

func newFailoverProxy(t *testing.T, target string) *failoverProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &failoverProxy{listener: listener, target: target, connections: map[net.Conn]bool{}, acceptDone: make(chan struct{})}
	go func() {
		defer close(p.acceptDone)
		for {
			front, err := listener.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			target := p.target
			p.mu.Unlock()
			if target == "" {
				_ = front.Close()
				continue
			}
			back, err := net.DialTimeout("tcp", target, time.Second)
			if err != nil {
				_ = front.Close()
				continue
			}
			p.mu.Lock()
			if target != p.target {
				p.mu.Unlock()
				_ = front.Close()
				_ = back.Close()
				continue
			}
			p.connections[front], p.connections[back] = true, true
			p.workers.Add(1)
			p.mu.Unlock()
			go func() {
				defer p.workers.Done()
				done := make(chan struct{})
				go func() { _, _ = io.Copy(back, front); _ = back.Close(); close(done) }()
				_, _ = io.Copy(front, back)
				_ = front.Close()
				_ = back.Close()
				<-done
				p.mu.Lock()
				delete(p.connections, front)
				delete(p.connections, back)
				p.mu.Unlock()
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-p.acceptDone
		p.switchTo("")
		p.workers.Wait()
	})
	return p
}

func (p *failoverProxy) switchTo(target string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.target = target
	for conn := range p.connections {
		_ = conn.Close()
	}
}

type failoverDatabase struct {
	Dir  string `json:"data_dir"`
	Port int    `json:"port"`
	PID  int    `json:"pid"`
}

type failoverPair struct {
	t                   *testing.T
	ctx                 context.Context
	bin, root, evidence string
	Primary, Standby    failoverDatabase
	Proxy               *failoverProxy
}

func (p *failoverPair) command(ctx context.Context, name string, args ...string) {
	p.t.Helper()
	output, err := exec.CommandContext(ctx, filepath.Join(p.bin, name), args...).CombinedOutput()
	log, openErr := os.OpenFile(filepath.Join(p.root, "commands.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if openErr == nil {
		_, _ = log.Write(output)
		_ = log.Close()
	}
	if err != nil {
		p.t.Fatalf("private PostgreSQL %s failed: %v\n%s", name, err, output)
	}
	if openErr != nil {
		p.t.Fatal(openErr)
	}
}

func (p *failoverPair) record(db failoverDatabase) {
	p.t.Helper()
	path := filepath.Join(p.evidence, "database-resources.jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := fmt.Fprintf(file, "{\"data_dir\":%q,\"pid\":%d}\n", db.Dir, db.PID); err != nil {
		p.t.Fatal(err)
	}
}

func (p *failoverPair) start(db *failoverDatabase) {
	p.t.Helper()
	p.record(*db) // Keep the owned directory registered even if startup fails.
	options := fmt.Sprintf("-p %d -c listen_addresses=127.0.0.1 -c unix_socket_directories='' -c shared_memory_type=mmap -c dynamic_shared_memory_type=mmap -c wal_level=replica -c max_wal_senders=5 -c hot_standby=on", db.Port)
	p.command(p.ctx, "pg_ctl", "-D", db.Dir, "-l", filepath.Join(db.Dir, "server.log"), "-o", options, "-t", "20", "-w", "start")
	raw, err := os.ReadFile(filepath.Join(db.Dir, "postmaster.pid"))
	if err != nil {
		p.t.Fatal(err)
	}
	db.PID, err = strconv.Atoi(strings.SplitN(string(raw), "\n", 2)[0])
	if err != nil || db.PID < 1 {
		p.t.Fatalf("invalid private PostgreSQL PID: %v", err)
	}
	p.record(*db)
}

func (db failoverDatabase) address() string { return fmt.Sprintf("127.0.0.1:%d", db.Port) }
func (db failoverDatabase) dsn() string {
	return "postgresql://sematest@" + db.address() + "/postgres?sslmode=disable"
}

func newFailoverPair(t *testing.T, ctx context.Context, mode, evidence string) *failoverPair {
	t.Helper()
	bin := os.Getenv("SEMA_TEST_PG_BIN")
	if bin == "" {
		t.Skip("requires the local PostgreSQL wrapper")
	}
	p := &failoverPair{t: t, ctx: ctx, bin: bin, evidence: evidence, root: filepath.Join(evidence, "database-failover-"+mode)}
	if err := os.Mkdir(p.root, 0o700); err != nil {
		t.Fatal(err)
	}
	p.Primary = failoverDatabase{Dir: filepath.Join(p.root, "primary"), Port: freeLoopbackPort(t)}
	p.Standby = failoverDatabase{Dir: filepath.Join(p.root, "standby"), Port: freeLoopbackPort(t)}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		for _, db := range []failoverDatabase{p.Standby, p.Primary} {
			if _, err := os.Stat(filepath.Join(db.Dir, "postmaster.pid")); os.IsNotExist(err) {
				continue
			}
			output, err := exec.CommandContext(cleanup, filepath.Join(p.bin, "pg_ctl"), "-D", db.Dir, "-m", "immediate", "-t", "15", "-w", "stop").CombinedOutput()
			if err != nil {
				t.Errorf("private PostgreSQL cleanup %s: %v\n%s", db.Dir, err, output)
			}
		}
	})
	p.command(ctx, "initdb", "-D", p.Primary.Dir, "-A", "trust", "-U", "sematest", "--no-locale", "-E", "UTF8")
	p.start(&p.Primary)
	p.command(ctx, "pg_basebackup", "-d", p.Primary.dsn(), "-D", p.Standby.Dir, "-X", "stream", "-R", "-c", "fast")
	file, err := os.OpenFile(filepath.Join(p.Standby.Dir, "postgresql.auto.conf"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(file, "\nprimary_conninfo = 'host=127.0.0.1 port=%d user=sematest application_name=p28_standby'\n", p.Primary.Port)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	p.start(&p.Standby)
	db, err := pgx.Connect(ctx, p.Primary.dsn())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	for _, sql := range []string{"ALTER SYSTEM SET synchronous_standby_names = 'p28_standby'", "ALTER SYSTEM SET synchronous_commit = 'remote_apply'", "SELECT pg_reload_conf()"} {
		if _, err := db.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var ready bool
		if err := db.QueryRow(ctx, `SELECT current_setting('synchronous_commit')='remote_apply' AND EXISTS(SELECT 1 FROM pg_stat_replication WHERE application_name='p28_standby' AND sync_state='sync' AND state='streaming')`).Scan(&ready); err != nil {
			t.Fatal(err)
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("private synchronous standby did not become ready")
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.Proxy = newFailoverProxy(t, p.Primary.address())
	t.Setenv("SEMA_TEST_PG", "postgresql://sematest@"+p.Proxy.listener.Addr().String()+"/postgres?sslmode=disable")
	return p
}

func databaseSnapshot(t *testing.T, ctx context.Context, db failoverDatabase) map[string]any {
	t.Helper()
	conn, err := pgx.Connect(ctx, db.dsn())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var system string
	var recovery bool
	var timeline int64
	var port int
	if err := conn.QueryRow(ctx, `SELECT inet_server_port()`).Scan(&port); err != nil || port != db.Port {
		t.Fatalf("unexpected database port: %d: %v", port, err)
	}
	if err := conn.QueryRow(ctx, `SELECT system_identifier::text FROM pg_control_system()`).Scan(&system); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&recovery); err != nil {
		t.Fatal(err)
	}
	if recovery {
		if err := conn.QueryRow(ctx, `SELECT timeline_id FROM pg_control_checkpoint()`).Scan(&timeline); err != nil {
			t.Fatal(err)
		}
	} else {
		var filename string
		if err := conn.QueryRow(ctx, `SELECT pg_walfile_name(pg_current_wal_lsn())`).Scan(&filename); err != nil {
			t.Fatal(err)
		}
		timeline, err = strconv.ParseInt(filename[:8], 16, 64)
		if err != nil {
			t.Fatal(err)
		}
	}
	return map[string]any{"system_id": system, "in_recovery": recovery, "timeline": timeline, "port": port, "pid": db.PID, "observed_at": time.Now().UTC()}
}
