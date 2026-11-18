package turnrelay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrUnknownSession reports that the relay holds no record of the session.
var ErrUnknownSession = errors.New("turnrelay: unknown session")

// Client calls a relay's control API.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

func NewClient(baseURL, token string) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" {
		return nil, errors.New("turnrelay: control URL must be http(s)://host[:port]")
	}
	if len(token) < MinControlTokenBytes {
		return nil, errors.New("turnrelay: control token too short")
	}
	return &Client{BaseURL: strings.TrimSuffix(baseURL, "/"), Token: token, HTTP: &http.Client{Timeout: 10 * time.Second}}, nil
}

func (c *Client) do(ctx context.Context, method, path string, body any, want int, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("turnrelay: %s %s: %w", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotFound {
		return ErrUnknownSession
	}
	if res.StatusCode != want {
		detail, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("turnrelay: %s %s: status %d: %s", method, path, res.StatusCode, strings.TrimSpace(string(detail)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(out)
}

func (c *Client) Assign(ctx context.Context, req AssignRequest) (AssignResponse, error) {
	var out AssignResponse
	err := c.do(ctx, http.MethodPost, "/v1/relays", req, http.StatusCreated, &out)
	if err == nil && out.Session != req.Session {
		err = errors.New("turnrelay: assignment for another session")
	}
	return out, err
}

// Revoke returns nil only when the relay confirmed closure (or never had the session).
func (c *Client) Revoke(ctx context.Context, session string) error {
	err := c.do(ctx, http.MethodDelete, "/v1/relays/"+url.PathEscape(session), nil, http.StatusNoContent, nil)
	if errors.Is(err, ErrUnknownSession) {
		return nil
	}
	return err
}

func (c *Client) Stats(ctx context.Context, session string) (Stats, error) {
	var out Stats
	err := c.do(ctx, http.MethodGet, "/v1/relays/"+url.PathEscape(session), nil, http.StatusOK, &out)
	return out, err
}
