package agentrpc

import (
	"errors"
	"net"
)

// RequireLoopback keeps unqualified development compositions off external interfaces.
func RequireLoopback(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("agentrpc: development endpoint must be loopback")
	}
	return nil
}
