//go:build !darwin && !linux

package term

// Release builds target darwin and linux; elsewhere output stays plain.
func isTerminal(uintptr) bool { return false }

func withoutEcho(uintptr, func() error) error { return errNoTerminal }
