//go:build !linux

package pgpool

import (
	"syscall"
	"time"
)

// userTimeout is Linux only; elsewhere keepalive and the pool's timeouts bound the wait.
func userTimeout(time.Duration) func(network, address string, c syscall.RawConn) error {
	return nil
}
