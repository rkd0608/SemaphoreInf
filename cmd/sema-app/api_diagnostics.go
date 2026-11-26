package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"time"
)

func orgAPITransportClass(err error) string {
	var dns *net.DNSError
	var tlsCert *tls.CertificateVerificationError
	var tlsAlert tls.AlertError
	var tlsRecord tls.RecordHeaderError
	var unknownCA x509.UnknownAuthorityError
	var op *net.OpError
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &tlsCert), errors.As(err, &tlsAlert),
		errors.As(err, &tlsRecord), errors.As(err, &unknownCA):
		return "tls"
	case errors.As(err, &network) && network.Timeout():
		return "deadline"
	case errors.As(err, &op) && op.Op == "dial":
		return "connect"
	default:
		return "transport"
	}
}

var orgAPIRequestID = regexp.MustCompile(`^req_[A-Z2-7]{26}$`)

// The opt-in receipt uses only fixed labels and correlation IDs. Endpoints, request
// headers, response bodies, and underlying error strings may contain private data.
func recordOrgAPIFailure(phase, class, method string, response *http.Response) {
	if os.Getenv("SEMA_API_DIAGNOSTICS") != "1" {
		return
	}
	event := struct {
		At        time.Time `json:"at"`
		EventID   string    `json:"event_id"`
		Phase     string    `json:"phase"`
		Class     string    `json:"class"`
		Method    string    `json:"method"`
		Status    int       `json:"status,omitempty"`
		RequestID string    `json:"request_id,omitempty"`
	}{At: time.Now().UTC(), EventID: rand.Text(), Phase: phase, Class: class, Method: method}
	if response != nil {
		event.Status = response.StatusCode
		if id := response.Header.Get("X-Request-ID"); orgAPIRequestID.MatchString(id) {
			event.RequestID = id
		}
	}
	data, err := json.Marshal(event)
	if err == nil {
		fmt.Fprintf(os.Stderr, "sema-api-diagnostic %s\n", data)
	}
}
