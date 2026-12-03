//go:build darwin || linux

package buildsource

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func openRegular(root *os.Root, name string) (*os.File, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	var stat unix.Stat_t
	if err == nil {
		err = unix.Fstat(int(file.Fd()), &stat)
	}
	if err != nil || !info.Mode().IsRegular() || stat.Nlink != 1 {
		_ = file.Close()
		return nil, errors.New("source requires a regular file with one hard link")
	}
	return file, nil
}
