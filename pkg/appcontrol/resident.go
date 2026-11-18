package appcontrol

import (
	"encoding/hex"
	"errors"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// ResidentControlPath accepts the opt-in runtime's private lifecycle commands.
const ResidentControlPath = appspec.ResidentControlPath

const (
	ResidentSessionHeader = "X-Semaphore-Resident-Session"
	ResidentEpochHeader   = "X-Semaphore-Resident-Attachment"
	ResidentStart         = "start"
	ResidentResume        = "reattach"
	ResidentDetach        = "detach"
	ResidentEnd           = "end"

	ResidentClientLost      = "resident_client_lost"
	ResidentDetachFailed    = "resident_detach_unconfirmed"
	ResidentEndFailed       = "resident_end_unconfirmed"
	ResidentGraceExpired    = "reconnect_timeout"
	ResidentReattachFailed  = "resident_reattach_unconfirmed"
	ResidentPlaybackInvalid = "resident_playback_invalid"
	ResumeGrantPrefix       = "rs_"
	ResumeGrantHeader       = "X-Semaphore-Resume-Grant"
	PlaybackOutputEvent     = "playback.output"
)

var (
	ErrResidentNotDetached = errors.New("resident session is not detached")
	ErrResidentStateLost   = errors.New("resident session state is unavailable")
)

func ValidResumeGrant(token string) bool {
	value, ok := strings.CutPrefix(token, ResumeGrantPrefix)
	if !ok || len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// ResidentCommand identifies the exact logical session and attachment affected by a
// lifecycle command. A qualified runtime echoes the command after applying it.
type ResidentCommand struct {
	Action          string                    `json:"action"`
	SessionID       string                    `json:"session_id"`
	AttachmentEpoch int64                     `json:"attachment_epoch"`
	Playback        *ResidentPlaybackBoundary `json:"playback,omitempty"`
}

// ResidentPlaybackBoundary records the prefixes the gateway wrote and the player acknowledged.
// Both use sequence numbers within the attachment named on the command.
type ResidentPlaybackBoundary struct {
	AcceptedThrough uint64 `json:"accepted_through"`
	PlayedThrough   uint64 `json:"played_through"`
}

// ResidentReceipt echoes the command. A playback-aware detach also reports how far the runtime
// generated after it has retired output beyond the played boundary.
type ResidentReceipt struct {
	ResidentCommand
	GeneratedThrough *uint64 `json:"generated_through,omitempty"`
}
