// Package crusoeprov implements Crusoe API access for the shared provider boundary.
// A successful API read is not boot-image attestation or permission to allocate GPUs.
package crusoeprov

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const origin = "https://api.cloud.crusoe.ai"
const maxResponse = 2 << 20

var accessID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type Credentials struct {
	AccessKeyID string `json:"-"`
	SecretKey   string `json:"-"`
}
type CredentialSource func(context.Context) (Credentials, error)

// Client never follows redirects or puts credentials in URLs/errors. Provider API
// credentials are control-plane-only; they must not be passed into worker startup scripts.
type Client struct {
	credentials CredentialSource
	http        *http.Client
	now         func() time.Time
}

func NewClient(credentials CredentialSource, transport http.RoundTripper) (*Client, error) {
	if credentials == nil {
		return nil, errors.New("Crusoe credentials source is required")
	}
	return &Client{credentials: credentials, http: &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, now: time.Now}, nil
}

// APIError exposes only the HTTP status. Raw responses may contain sensitive inputs.
type APIError struct{ Status int }

func (e *APIError) Error() string { return "Crusoe API request refused" }
func signature(c Credentials, path, query, method, timestamp string) (string, error) {
	if !accessID.MatchString(c.AccessKeyID) || len(c.SecretKey) > 4096 {
		return "", errors.New("invalid Crusoe credentials")
	}
	secret, err := base64.RawURLEncoding.DecodeString(c.SecretKey)
	if err != nil || len(secret) == 0 {
		return "", errors.New("invalid Crusoe credentials")
	}
	m := hmac.New(sha256.New, secret)
	_, _ = io.WriteString(m, path+"\n"+query+"\n"+method+"\n"+timestamp+"\n")
	return "Bearer 1.0:" + c.AccessKeyID + ":" + base64.RawURLEncoding.EncodeToString(m.Sum(nil)), nil
}

// Call sends a bounded request to the fixed Crusoe API. Callers own pagination and
// must refuse partial inventory; transport/5xx errors never imply a create did not happen.
func (c *Client) Call(ctx context.Context, method, path string, query url.Values, body, out any) error {
	if !strings.HasPrefix(path, "/v1/") || strings.Contains(path, "..") || strings.ContainsAny(path, "?#%\\\r\n") {
		return errors.New("invalid Crusoe API path")
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return errors.New("unsupported Crusoe HTTP method")
	}
	if method == http.MethodGet && body != nil {
		return errors.New("Crusoe GET cannot carry a body")
	}
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil || len(raw) > 64<<10 {
			return errors.New("Crusoe request exceeds bound or is invalid")
		}
	}
	credentials, err := c.credentials(ctx)
	if err != nil {
		return errors.New("Crusoe credentials unavailable")
	}
	encoded := query.Encode()
	stamp := c.now().UTC().Format(time.RFC3339)
	authorization, err := signature(credentials, path, encoded, method, stamp)
	if err != nil {
		return err
	}
	target := origin + path
	if encoded != "" {
		target += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(raw))
	if err != nil {
		return errors.New("invalid Crusoe request")
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set("X-Crusoe-Timestamp", stamp)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.New("Crusoe request transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{Status: resp.StatusCode}
	}
	if resp.ContentLength > maxResponse {
		return errors.New("Crusoe response exceeds bound")
	}
	raw, err = io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return errors.New("Crusoe response exceeds bound or cannot be read")
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return errors.New("invalid Crusoe JSON response")
	}
	return nil
}
