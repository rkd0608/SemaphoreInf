//go:build darwin || linux

package term

import "golang.org/x/sys/unix"

// withoutEcho runs read with the terminal's echo off, restoring it afterwards.
func withoutEcho(fd uintptr, read func() error) error {
	saved, err := unix.IoctlGetTermios(int(fd), getTermios)
	if err != nil {
		return err
	}
	quiet := *saved
	quiet.Lflag &^= unix.ECHO
	quiet.Lflag |= unix.ICANON | unix.ISIG
	if err := unix.IoctlSetTermios(int(fd), setTermios, &quiet); err != nil {
		return err
	}
	defer func() { _ = unix.IoctlSetTermios(int(fd), setTermios, saved) }()
	return read()
}
