package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

// runView is sema-app run at a terminal: a measured build, then "Ready" once the local
// control address reports the app ready, above the server's own output. Nil when the
// output is not a terminal, so piped runs print exactly what they always did.
type runView struct {
	m    term.Mode
	out  io.Writer
	name string
}

func newRunView(out io.Writer, name string) *runView {
	m := writerMode(out)
	if !m.Interactive {
		return nil
	}
	_ = term.Println(out, m.Header("run", name+m.Text(" · on this machine")))
	_ = term.Println(out, "")
	return &runView{m: m, out: out, name: name}
}

// build runs the image build with its log hidden behind a spinner, and shows the log's
// end when it fails. A nil view forwards the log as before.
func (v *runView) build(tag string, run func(io.Writer) error) error {
	if v == nil {
		return run(nil)
	}
	started := time.Now()
	spin := v.m.Spin(v.out, "Building "+tag)
	log := newBuildKitLog(nil, func(step string) { spin.SetLabel("Building · " + step) })
	err := run(log)
	if err != nil {
		spin.Stop(v.m.Render(term.Step{Glyph: term.GlyphFail, Label: "Build", Detail: tag, Elapsed: time.Since(started)}))
		for _, line := range log.lastLines() {
			_ = term.Println(v.out, "    "+v.m.Paint(term.ToneDim, inert(v.m, line)))
		}
		return err
	}
	steps, cached := log.stats()
	detail := tag
	if steps > 0 {
		detail = fmt.Sprintf("%s · %s, %d cached", tag, plural(steps, "step"), cached)
	}
	spin.Stop(v.m.Render(term.Step{Glyph: term.GlyphDone, Label: "Build", Detail: detail, Elapsed: time.Since(started)}))
	return nil
}

// readyHint is how to try the app once it is ready.
func readyHint(protocol, dir, sessionURL string) string {
	if protocol == "http_stream" {
		return fmt.Sprintf("cd %s && curl -N -H \"Authorization: Bearer $(cat %s)\" %s", shellQuote(dir), devSessionFile, sessionURL)
	}
	return "cd " + shellQuote(dir) + " && ./client.sh"
}

// watchReady prints the gateway now and "Ready" when the control address first reports
// ready. The returned func stops watching.
func (v *runView) watchReady(control, token, sessionURL, hint string) func() {
	_ = term.Println(v.out, v.m.Render(term.Step{Glyph: term.GlyphActive, Label: "Gateway", Detail: sessionURL}))
	_ = term.Println(v.out, "  "+v.m.Paint(term.ToneDim, v.m.Text("── server output · Ctrl-C to stop ──")))
	ctx, cancel := context.WithCancel(context.Background())
	started := time.Now()
	go func() {
		if waitLocalReady(ctx, &http.Client{Timeout: 2 * time.Second}, control, token) == nil {
			_ = term.Println(v.out, "\n"+v.m.Render(term.Step{Glyph: term.GlyphDone, Label: "Ready", Detail: "health passed; try it from another terminal", Elapsed: time.Since(started)})+
				"\n"+v.m.Next(hint, "")+"\n")
		}
	}()
	return cancel
}

// waitLocalReady polls the local control address's /status until it reports ready.
func waitLocalReady(ctx context.Context, client *http.Client, control, token string) error {
	for {
		if ready, err := localReady(ctx, client, control, token); err == nil && ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func localReady(ctx context.Context, client *http.Client, control, token string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+control+"/status", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, errors.New(resp.Status)
	}
	var status struct {
		Ready bool `json:"ready"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&status); err != nil {
		return false, err
	}
	return status.Ready, nil
}

// devControlAddress is the management address run passes on, as devGatewayAddress is the gateway's.
func devControlAddress(args, chosen []string) string {
	for _, list := range [][]string{args, chosen} {
		if value, ok := flagValue(list, "control"); ok {
			return value
		}
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(devControlPort))
}
