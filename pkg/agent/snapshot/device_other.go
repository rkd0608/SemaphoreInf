//go:build !linux

package snapshot

import "errors"

// StatDevice is Linux-only; snapshots run only on Linux workers.
func StatDevice(string) (DeviceInfo, error) {
	return DeviceInfo{}, errors.New("snapshot: device nodes are read only on Linux")
}
