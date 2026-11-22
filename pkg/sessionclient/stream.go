package sessionclient

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// StreamHTTP sends one admitted streaming HTTP request using a freshly issued one-use grant
// (CORE-03f). The response's status and bytes are the app's own answer; read the body to the
// end and close it. The returned session ID names the admitted streaming session.
func StreamHTTP(ctx context.Context, endpoint, grant, method, path, contentType string, body io.Reader) (*http.Response, string, error) {
	credential, err := streamingGrant(grant)
	if err != nil {
		return nil, "", err
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, "", errors.New("gateway must use https or numeric loopback http")
	}
	request, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, "", err
	}
	request.Header = AdmissionHeaders(ctx, "Bearer "+credential)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if path != "" {
		request.URL.Path = strings.TrimSuffix(u.Path, "/") + "/stream/" + strings.TrimPrefix(path, "/")
	} else {
		request.URL.Path = strings.TrimSuffix(u.Path, "/") + "/stream"
	}
	client := *http.DefaultClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", errors.New("could not reach the streaming session endpoint")
	}
	id := response.Header.Get("X-Semaphore-Session-ID")
	if !appcontrol.ValidSessionID(id) {
		// The platform refused before the app answered; an app answer always names its session.
		refused := RefusalFrom(response)
		if refused.Status == 0 {
			return nil, "", errors.New("the gateway returned no session and no refusal")
		}
		return nil, "", refused
	}
	return response, id, nil
}

// streamingGrant validates the one-use credential shape before anything is sent.
func streamingGrant(grant string) (string, error) {
	body, ok := strings.CutPrefix(grant, appcontrol.SessionGrantPrefix)
	_, err := hex.DecodeString(body)
	if !ok || len(body) != 64 || err != nil {
		return "", errors.New("a one-use session grant is required")
	}
	return grant, nil
}

// StreamResult is one streaming request's client-side observation for load and acceptance
// runs: what arrived and when, without interpreting the app's bytes.
type StreamResult struct {
	SessionID string        `json:"session_id"`
	Status    int           `json:"status"`
	Bytes     int64         `json:"bytes"`
	Chunks    int           `json:"chunks"`
	FirstByte time.Duration `json:"first_byte_s,omitempty"`
	Elapsed   time.Duration `json:"elapsed_s"`
}

// ReadStream reads the admitted response to its end, flushing between chunks, and returns the
// observation. The caller still owns closing the body.
func ReadStream(response *http.Response, started time.Time) (StreamResult, error) {
	result := StreamResult{SessionID: response.Header.Get("X-Semaphore-Session-ID"), Status: response.StatusCode}
	buffer := make([]byte, 32*1024)
	for {
		n, err := response.Body.Read(buffer)
		if n > 0 {
			if result.Bytes == 0 {
				result.FirstByte = time.Since(started)
			}
			result.Bytes += int64(n)
			result.Chunks++
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				result.Elapsed = time.Since(started)
				return result, nil
			}
			result.Elapsed = time.Since(started)
			return result, err
		}
	}
}
