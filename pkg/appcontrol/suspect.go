package appcontrol

// Suspect reasons: fixed codes for a dial that never reached the app (ADR-093). They are
// stored on the replica, shown to operators and used as metric labels.
const (
	SuspectUnreachable    = "session_dial_unreachable"
	SuspectTimeout        = "session_dial_timeout"
	SuspectAppUnavailable = "session_dial_app_unavailable"
	SuspectNotServing     = "session_dial_not_serving"
)

// ValidSuspectReason reports whether reason is one of the fixed suspect codes.
func ValidSuspectReason(reason string) bool {
	switch reason {
	case SuspectUnreachable, SuspectTimeout, SuspectAppUnavailable, SuspectNotServing:
		return true
	}
	return false
}
