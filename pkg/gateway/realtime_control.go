package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

const (
	controlAttempts  = 3
	controlMaxWindow = 2 * time.Second
)

// controlURL is the adapter's control route on the replica that serves the lease: the
// endpoint's scheme and host, ADR-151's reserved path, no query.
func controlURL(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("gateway: control url from endpoint: invalid endpoint")
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: realtime.ControlPath}).String(), nil
}

// sendControl POSTs one control message to the replica through the same ingress transport the
// session's dial used (ADR-151 §9.2): at most three attempts within min(2 s, within), the same
// message_id each time. Delivery is advisory; the gateway enforces on its own clock, so a
// failure is only logged. A 204 or 404 ends the attempts; another status is logged and
// ignored.
func (p *AppProxy) sendControl(ctx context.Context, lease appcontrol.Lease, token string, msg realtime.ControlMessage, within time.Duration) {
	window := min(controlMaxWindow, within)
	if window <= 0 {
		window = 100 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	target, err := controlURL(lease.Endpoint)
	if err != nil {
		p.cfg.Logger.Warn("control message not sent", "session", lease.SessionID, "type", msg.Type, "error", err)
		return
	}
	msg.V = realtime.ClaimsVersion
	body, err := json.Marshal(msg)
	if err != nil {
		p.cfg.Logger.Warn("control message not encoded", "session", lease.SessionID, "error", err)
		return
	}
	client := &http.Client{Transport: http.DefaultTransport}
	header := http.Header{"Content-Type": {"application/json"}, realtime.ControlTokenHeader: {token}}
	if lease.Ingress != nil {
		if p.cfg.Ingress == nil {
			p.cfg.Logger.Warn("control message not sent: no ingress", "session", lease.SessionID)
			return
		}
		transport, release := p.ingressTransport(lease.Ingress.Identity)
		defer release()
		client.Transport = transport
		header.Set(ingress.ReplicaHeader, lease.Ingress.Replica)
		header.Set(ingress.GenerationHeader, strconv.FormatInt(lease.Ingress.Generation, 10))
	}
	var last error
	for attempt := 0; attempt < controlAttempts && ctx.Err() == nil; attempt++ {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			last = err
			break
		}
		request.Header = header.Clone()
		response, err := client.Do(request)
		if err != nil {
			last = err
			select {
			case <-ctx.Done():
			case <-time.After(window / controlAttempts / 2):
			}
			continue
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			p.cfg.Logger.Info("control message answered", "session", lease.SessionID, "type", msg.Type, "status", response.StatusCode)
		}
		return
	}
	p.cfg.Logger.Info("control message undelivered", "session", lease.SessionID, "type", msg.Type, "error", last)
}
