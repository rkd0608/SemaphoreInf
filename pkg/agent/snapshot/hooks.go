package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// EngineHook pauses an engine before a checkpoint and resumes it after a restore (ADR-153
// semafore-engines item 4). Pause must release the KV cache so it is not dumped.
type EngineHook interface {
	Name() string
	Pause(ctx context.Context) error
	Resume(ctx context.Context) error
}

// NoHook is for apps with no pause contract: the checkpoint carries whatever the GPU holds.
type NoHook struct{}

// Name implements EngineHook.
func (NoHook) Name() string { return "none" }

// Pause implements EngineHook.
func (NoHook) Pause(context.Context) error { return nil }

// Resume implements EngineHook.
func (NoHook) Resume(context.Context) error { return nil }

// newClient returns an HTTP client that never keeps a connection open: CRIU refuses to dump an
// established TCP connection unless told to, and a snapshot must hold no client connection.
// It never follows a redirect: a hook is a fixed loopback endpoint, and a customer engine's
// redirect must not steer the platform's request anywhere else.
func newClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{DisableKeepAlives: true, Proxy: nil},
		CheckRedirect: noRedirect,
	}
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// noRedirectClient returns c, or a copy of it that does not follow redirects.
func noRedirectClient(c *http.Client) *http.Client {
	cp := *c
	cp.CheckRedirect = noRedirect
	return &cp
}

// VLLMSleep uses vLLM's built-in sleep mode (server started with --enable-sleep-mode and
// VLLM_SERVER_DEV_MODE=1). Level 1 offloads the weights to host memory and discards the KV
// cache, so cuda-checkpoint has almost nothing left on the GPU and CRIU dumps the weights as
// ordinary host memory. Level 2 discards the weights too; a restore would then reload them,
// which defeats the snapshot, so only level 1 is accepted.
type VLLMSleep struct {
	BaseURL string // http://127.0.0.1:8000
	Client  *http.Client
	// Token is sent as a bearer token on every call when set (vLLM ignores it; an engine that
	// fronts vLLM with the track A gate needs it).
	Token ControlToken
}

// WithControlToken implements ControlTokenHook.
func (v VLLMSleep) WithControlToken(t ControlToken) EngineHook {
	v.Token = t
	return v
}

// Name implements EngineHook.
func (VLLMSleep) Name() string { return "vllm-sleep-1" }

func (v VLLMSleep) client() *http.Client {
	if v.Client != nil {
		return noRedirectClient(v.Client)
	}
	return newClient(120 * time.Second)
}

func (v VLLMSleep) endpoint(path string, q url.Values) (string, error) {
	u, err := url.Parse(strings.TrimRight(v.BaseURL, "/") + path)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("snapshot: vLLM base URL %q is not an http URL", v.BaseURL)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Pause implements EngineHook: POST /sleep?level=1, then confirm /is_sleeping.
func (v VLLMSleep) Pause(ctx context.Context) error {
	if err := v.post(ctx, "/sleep", url.Values{"level": {"1"}}); err != nil {
		return fmt.Errorf("snapshot: vLLM sleep: %w", err)
	}
	return v.expectSleeping(ctx, true)
}

// Resume implements EngineHook: POST /wake_up, then confirm the engine is awake.
func (v VLLMSleep) Resume(ctx context.Context) error {
	if err := v.post(ctx, "/wake_up", nil); err != nil {
		return fmt.Errorf("snapshot: vLLM wake_up: %w", err)
	}
	return v.expectSleeping(ctx, false)
}

func (v VLLMSleep) post(ctx context.Context, path string, q url.Values) error {
	u, err := v.endpoint(path, q)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return err
	}
	setBearer(req, v.Token)
	resp, err := v.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s returned %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (v VLLMSleep) expectSleeping(ctx context.Context, want bool) error {
	u, err := v.endpoint("/is_sleeping", nil)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	setBearer(req, v.Token)
	resp, err := v.client().Do(req)
	if err != nil {
		return fmt.Errorf("snapshot: vLLM is_sleeping: %w", err)
	}
	defer resp.Body.Close()
	var state struct {
		IsSleeping *bool `json:"is_sleeping"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&state); err != nil || state.IsSleeping == nil {
		return errors.New("snapshot: vLLM is_sleeping returned no is_sleeping field")
	}
	if *state.IsSleeping != want {
		return fmt.Errorf("snapshot: vLLM is_sleeping=%s, want %s", strconv.FormatBool(*state.IsSleeping), strconv.FormatBool(want))
	}
	return nil
}

// HTTPHook is the generic pause/resume handshake for engines that publish one (track A's
// semafore-engines contract, compatible with NVIDIA Snapshot's workload contract). Each URL
// is POSTed and must answer 2xx once the engine is paused or resumed. Track A's engines take
// pause at /snapshot/prepare and resume at /snapshot/resume, both behind the control token.
type HTTPHook struct {
	HookName  string
	PauseURL  string
	ResumeURL string
	Client    *http.Client
	// Token is sent as `Authorization: Bearer` on every call when set.
	Token ControlToken
	// CheckURL, when set, is a control route answered 2xx to the right token (track A: GET
	// /snapshot). After a restore rotates the token it confirms the engine took the new one.
	CheckURL string
}

// VerifyControlToken implements ControlTokenVerifier; without a CheckURL it checks nothing.
func (h HTTPHook) VerifyControlToken(ctx context.Context) error {
	if h.CheckURL == "" {
		return nil
	}
	return h.do(ctx, http.MethodGet, h.CheckURL)
}

// WithControlToken implements ControlTokenHook.
func (h HTTPHook) WithControlToken(t ControlToken) EngineHook {
	h.Token = t
	return h
}

func setBearer(req *http.Request, t ControlToken) {
	if t != "" {
		req.Header.Set("Authorization", "Bearer "+t.Reveal())
	}
}

// Name implements EngineHook.
func (h HTTPHook) Name() string {
	if h.HookName == "" {
		return "http"
	}
	return h.HookName
}

// Pause implements EngineHook.
func (h HTTPHook) Pause(ctx context.Context) error { return h.call(ctx, h.PauseURL) }

// Resume implements EngineHook.
func (h HTTPHook) Resume(ctx context.Context) error { return h.call(ctx, h.ResumeURL) }

func (h HTTPHook) call(ctx context.Context, raw string) error {
	return h.do(ctx, http.MethodPost, raw)
}

func (h HTTPHook) do(ctx context.Context, method, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("snapshot: hook URL %q is not an http URL", raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return err
	}
	setBearer(req, h.Token)
	client := newClient(120 * time.Second)
	if h.Client != nil {
		client = noRedirectClient(h.Client)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("snapshot: hook %s: %w", h.Name(), err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("snapshot: hook %s returned %d", h.Name(), resp.StatusCode)
	}
	return nil
}
