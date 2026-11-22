//go:build linux

package pgpool

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// TestBlackholedDatabaseFailsFastAndRecovers reproduces the R5 failover on Linux: PostgreSQL's
// replies are dropped (as when the old primary goes away), so nothing answers and nothing
// resets. Every waiting query must fail within a bounded time instead of holding a pool slot,
// and the pool must serve again soon after the database is reachable.
//
// It needs root and iptables (run in a container with NET_ADMIN) and SEMA_TEST_BLACKHOLE_PG.
func TestBlackholedDatabaseFailsFastAndRecovers(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_BLACKHOLE_PG")
	if dsn == "" {
		t.Skip("set SEMA_TEST_BLACKHOLE_PG and run as root with iptables")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	pool, err := New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// Fill the pool with live connections, as a busy service has.
	var warm sync.WaitGroup
	for range int(pool.Config().MaxConns) {
		warm.Go(func() { _, _ = pool.Exec(ctx, "SELECT pg_sleep(0.2)") })
	}
	warm.Wait()

	// Drop the database's replies: requests leave, nothing comes back, as when the old
	// primary is gone. (Dropping on OUTPUT instead makes the local kernel refuse the sends,
	// which changes TCP's retry timing and is not what a failover looks like.)
	rule := []string{"INPUT", "-p", "tcp", "--sport", port, "-j", "DROP"}
	iptables(t, append([]string{"-A"}, rule...)...)
	lifted := false
	lift := func() {
		if !lifted {
			iptables(t, append([]string{"-D"}, rule...)...)
			lifted = true
		}
	}
	defer lift()

	// Background work carries no deadline of its own, as the platform's loops do.
	const bound = 30 * time.Second
	n := int(pool.Config().MaxConns) + 2
	type result struct {
		waited time.Duration
		err    error
	}
	done := make(chan result, n)
	for range n {
		go func() {
			started := time.Now()
			_, err := pool.Exec(context.Background(), "SELECT 1")
			done <- result{time.Since(started), err}
		}()
	}
	for range n {
		select {
		case r := <-done:
			t.Logf("query on the dead database returned after %v: %v", r.waited.Round(time.Millisecond), r.err)
		case <-time.After(bound):
			t.Fatalf("a query on the dead database still waits after %v", bound)
		}
	}

	lift()
	deadline := time.Now().Add(30 * time.Second)
	for {
		attempt, stop := context.WithTimeout(ctx, 5*time.Second)
		_, err := pool.Exec(attempt, "SELECT 1")
		stop()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pool did not serve again within 30 s of the database returning: %v", err)
		}
		time.Sleep(time.Second)
	}
}

func iptables(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("iptables", args...).CombinedOutput(); err != nil {
		t.Fatalf("iptables %v: %v: %s", args, err, out)
	}
}
