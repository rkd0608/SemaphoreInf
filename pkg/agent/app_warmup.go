package agent

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// No proxy or redirects: a customer path only addresses its own loopback app.
var appWarmupClient = &http.Client{
	Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// warmup is called with the replica lock held after health, on every fresh process.
// The request is made once: retrying a mutating initialization could duplicate work.
func (r *AppReplica) warmup(ctx context.Context, observe appcontrol.StartupObserver) error {
	if r.spec.Warmup == nil {
		return nil
	}
	fail := func(err error) error {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return errors.Join(err, r.supervisor.StopAndVerify(cleanup))
	}
	if err := observe(ctx, appcontrol.StartupWarmup); err != nil {
		return fail(err)
	}
	call, cancel := context.WithTimeout(ctx, time.Duration(r.spec.Warmup.TimeoutS)*time.Second)
	defer cancel()
	u, err := url.Parse(r.supervisor.Launch.HealthURL)
	if err != nil {
		return fail(appcontrol.ErrStartupWarmupFailed)
	}
	path, err := url.ParseRequestURI(r.spec.Warmup.Path)
	if err != nil {
		return fail(appcontrol.ErrStartupWarmupFailed)
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment = path.Path, path.RawPath, "", ""
	req, err := http.NewRequestWithContext(call, http.MethodPost, u.String(), nil)
	if err != nil {
		return fail(appcontrol.ErrStartupWarmupFailed)
	}
	response, err := appWarmupClient.Do(req)
	if err == nil {
		// The response is opaque. Do not copy an engine body into errors or logs.
		_, err = io.Copy(io.Discard, io.LimitReader(response.Body, 8<<10))
		response.Body.Close()
		if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusNoContent {
			err = appcontrol.ErrStartupWarmupFailed
		}
	}
	if err != nil {
		if call.Err() != nil {
			return fail(errors.Join(appcontrol.ErrStartupWarmupFailed, call.Err()))
		}
		return fail(appcontrol.ErrStartupWarmupFailed)
	}
	if !r.supervisor.Running() {
		return fail(appcontrol.ErrStartupProcessExited)
	}
	health, err := http.NewRequestWithContext(call, http.MethodGet, r.supervisor.Launch.HealthURL, nil)
	if err == nil {
		var response *http.Response
		response, err = appWarmupClient.Do(health)
		if err == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusOK {
				err = appcontrol.ErrStartupWarmupFailed
			}
		}
	}
	if err != nil {
		return fail(errors.Join(appcontrol.ErrStartupWarmupFailed, call.Err()))
	}
	return nil
}
