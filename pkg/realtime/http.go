package realtime

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"
)

// ErrUnavailable answers any failure that is not a typed refusal; its cause is never sent.
var ErrUnavailable = &Error{Status: http.StatusServiceUnavailable, Code: "server_error", Message: "the service is temporarily unavailable", RetryAfter: time.Second}

// WriteHTTPError answers with OpenAI's error shape (ADR-151 §7.1), never cached. An error that
// is not an *Error is internal and its text is never sent.
func WriteHTTPError(w http.ResponseWriter, err error) {
	var e *Error
	if !errors.As(err, &e) {
		e = ErrUnavailable
	}
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(e.RetryAfter.Seconds())))))
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(e.Status)
	body := map[string]any{"type": e.Type(), "code": e.Code, "message": e.Message, "param": nil}
	if e.Param != "" {
		body["param"] = e.Param
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": body})
}
