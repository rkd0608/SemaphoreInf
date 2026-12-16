//go:build darwin || linux

package term

import "golang.org/x/sys/unix"

// isTerminal reports whether fd is a terminal: the termios read succeeds only on one.
// /dev/null and files are character devices or regular files and fail it.
func isTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetTermios(int(fd), getTermios)
	return err == nil
}
