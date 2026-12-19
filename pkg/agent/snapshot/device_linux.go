//go:build linux

package snapshot

import (
	"fmt"
	"syscall"
)

// StatDevice reads a host device node's type and numbers for a CDI device edit.
func StatDevice(path string) (DeviceInfo, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return DeviceInfo{}, fmt.Errorf("stat %s: %w", path, err)
	}
	var typ string
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFCHR:
		typ = "c"
	case syscall.S_IFBLK:
		typ = "b"
	default:
		return DeviceInfo{}, fmt.Errorf("%s is not a device node", path)
	}
	rdev := uint64(st.Rdev) //nolint:unconvert // Rdev's width differs between architectures
	major := int64((rdev>>8)&0xfff | (rdev>>32)&^0xfff)
	minor := int64(rdev&0xff | (rdev>>12)&^0xff)
	return DeviceInfo{Type: typ, Major: major, Minor: minor, FileMode: st.Mode & 0o7777}, nil
}
