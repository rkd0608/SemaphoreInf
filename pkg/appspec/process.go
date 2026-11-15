package appspec

import "errors"

// Process is the optional process section. By default the platform starts every app under a
// minimal init process, so an app that installs no SIGTERM handler still stops at once on
// recycle instead of waiting out the stop grace. {"pid1": true} opts out: the app itself is
// PID 1, as images that run their own init system (for example s6-overlay v3) require. Such an
// app receives SIGTERM directly and must handle it; otherwise every recycle waits the full
// grace before the container is killed. Specs without the section keep their canonical digest.
type Process struct {
	PID1 bool `json:"pid1"`
}

func (p Process) validate() error {
	if !p.PID1 {
		return errors.New("app spec: the process section accepts only {\"pid1\": true}; omit it for the default init process")
	}
	return nil
}

// AppIsPID1 reports whether the app opted out of the platform init process.
func (s Spec) AppIsPID1() bool {
	return s.Process != nil && s.Process.PID1
}
