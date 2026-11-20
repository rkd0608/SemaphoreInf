package appcontrol

// MaxRecordedReplies bounds the reply times kept per session.
const MaxRecordedReplies = 200

// SessionTiming is what the gateway measures for one session from message boundaries only,
// never payloads (ADR-107). Durations are whole milliseconds; nil means not observed.
type SessionTiming struct {
	// FirstOutputMS: the session connected → the app's first message.
	FirstOutputMS *int `json:"first_output_ms,omitempty"`
	// FirstResponseMS: the client's first message → the app's next message.
	FirstResponseMS *int `json:"first_response_ms,omitempty"`
	// Replies counts exchanges: a client message after the app last spoke, answered by the app.
	Replies int `json:"replies"`
	// ReplyMS holds the first MaxRecordedReplies reply times, in order.
	ReplyMS []int `json:"reply_ms,omitempty"`
	// MaxStallMS: the longest pause between two app messages with no client message between.
	MaxStallMS *int `json:"max_stall_ms,omitempty"`
	// Final marks the measurement taken when the session ended.
	Final bool `json:"final"`
}
