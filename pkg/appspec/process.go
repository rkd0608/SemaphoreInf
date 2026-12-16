package appspec

import (
	"errors"
	"strconv"
	"strings"
)

// Process is the optional process section. Specs without it keep their canonical digest, and
// adding the user and strict fields left the digest of a pid1-only section unchanged.
//
//   - By default the platform starts every app under a minimal init process, so an app that
//     installs no SIGTERM handler still stops at once on recycle. {"pid1": true} opts out: the
//     app itself is PID 1, as images that run their own init system require, and must handle
//     SIGTERM.
//   - By default the app runs as its image's own user (ADR-069). "user" declares an explicit
//     numeric "UID[:GID]", root ("0") included.
//   - "strict": true opts in to the strict container profile: a non-root user (65532:65532
//     unless "user" says otherwise), a read-only root with a size-bounded /tmp scratch, and
//     every Linux capability dropped.
type Process struct {
	// PID1 runs the app itself as PID 1 instead of under the platform's init; it must then
	// handle SIGTERM.
	PID1 bool `json:"pid1"`
	// User runs the app as a numeric "UID" or "UID:GID" instead of the image's user.
	User string `json:"user,omitempty"`
	// Strict applies the strict profile: non-root user, read-only root with a bounded /tmp,
	// no Linux capabilities.
	Strict bool `json:"strict,omitempty"`
}

// StrictDefaultUser runs strict-profile apps that declare no user.
const StrictDefaultUser = "65532:65532"

func (p Process) validate() error {
	if !p.PID1 && p.User == "" && !p.Strict {
		return errors.New(`app spec: the process section needs at least one of "pid1": true, "user" or "strict": true; omit it for the defaults`)
	}
	if p.User != "" && !validNumericUser(p.User) {
		return errors.New(`app spec: process.user must be a numeric "UID" or "UID:GID" below 2^32`)
	}
	return nil
}

func validNumericUser(user string) bool {
	parts := strings.Split(user, ":")
	if len(parts) > 2 {
		return false
	}
	for _, part := range parts {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil || strconv.FormatUint(n, 10) != part {
			return false
		}
	}
	return true
}

// AppIsPID1 reports whether the app opted out of the platform init process.
func (s Spec) AppIsPID1() bool {
	return s.Process != nil && s.Process.PID1
}

// ContainerUser is the user the platform passes explicitly, or "" for the image's own user.
func (s Spec) ContainerUser() string {
	switch {
	case s.Process == nil:
		return ""
	case s.Process.User != "":
		return s.Process.User
	case s.Process.Strict:
		return StrictDefaultUser
	}
	return ""
}

// StrictContainer reports whether the app opted in to the strict container profile.
func (s Spec) StrictContainer() bool {
	return s.Process != nil && s.Process.Strict
}
