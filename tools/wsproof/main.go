// Real-client fixture for CORE-03a: the production gateway.AppProxy in front of an opaque echo
// app, with a single-use grant authority and an app page served on a separate origin.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

var logMu sync.Mutex

func event(fields map[string]any) {
	fields["t"] = time.Now().UTC().Format(time.RFC3339Nano)
	data, _ := json.Marshal(fields)
	logMu.Lock()
	defer logMu.Unlock()
	fmt.Println(string(data))
}

type authority struct {
	mu       sync.Mutex
	endpoint string
	grants   map[string]bool
	sessions int
}

func (a *authority) lease(app string) (appcontrol.Lease, error) {
	idle := 30 * time.Second
	switch app {
	case "echo":
	case "idle":
		idle = time.Second
	default:
		return appcontrol.Lease{}, appcontrol.ErrUnknownApp
	}
	a.mu.Lock()
	a.sessions++
	id := "s" + strconv.Itoa(a.sessions)
	a.mu.Unlock()
	return appcontrol.Lease{SessionID: id, TenantID: "tenant", App: app, Endpoint: a.endpoint, IdleTimeout: idle, MaxDuration: time.Minute}, nil
}

func (a *authority) Acquire(_ context.Context, _, app string) (appcontrol.Lease, error) {
	return a.lease(app)
}

func (a *authority) AcquireGrant(_ context.Context, token, app string) (appcontrol.Lease, error) {
	a.mu.Lock()
	unused := a.grants[token]
	delete(a.grants, token)
	a.mu.Unlock()
	if !unused {
		event(map[string]any{"event": "grant_refused", "app": app})
		return appcontrol.Lease{}, appcontrol.ErrSessionGrant
	}
	return a.lease(app)
}

func (a *authority) Connected(_ context.Context, l appcontrol.Lease) error {
	event(map[string]any{"event": "connected", "session": l.SessionID, "app": l.App})
	return nil
}

func (a *authority) Release(_ context.Context, l appcontrol.Lease, reason string, touched bool) error {
	event(map[string]any{"event": "release", "session": l.SessionID, "reason": reason, "touched": touched})
	return nil
}

func (a *authority) mint() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	grant := appcontrol.SessionGrantPrefix + hex.EncodeToString(raw)
	a.mu.Lock()
	a.grants[grant] = true
	a.mu.Unlock()
	return grant
}

// statusRecorder logs refused handshakes and passes hijacking through for upgrades.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) { s.status = code; s.ResponseWriter.WriteHeader(code) }

func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	s.status = http.StatusSwitchingProtocols
	return s.ResponseWriter.(http.Hijacker).Hijack()
}

func appServer(w http.ResponseWriter, r *http.Request) {
	event(map[string]any{
		"event": "app_upgrade", "authorization": r.Header.Get("Authorization") != "", "cookie": r.Header.Get("Cookie") != "",
		"origin": r.Header.Get("Origin"), "protocols": r.Header.Values("Sec-WebSocket-Protocol"), "query": r.URL.RawQuery,
	})
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"chat.v2"}})
	if err != nil {
		return
	}
	defer func() { _ = c.CloseNow() }()
	c.SetReadLimit(1 << 20)
	ctx := context.Background()
	for {
		kind, data, err := c.Read(ctx)
		if err != nil {
			var ce websocket.CloseError
			reason := err.Error()
			if errors.As(err, &ce) {
				reason = ce.Reason
			}
			event(map[string]any{"event": "app_end", "code": int(websocket.CloseStatus(err)), "reason": reason})
			return
		}
		text := string(data)
		if kind == websocket.MessageText && strings.HasPrefix(text, "close:") {
			parts := strings.SplitN(text, ":", 3)
			code, _ := strconv.Atoi(parts[1])
			event(map[string]any{"event": "app_close", "code": code, "reason": parts[2]})
			_ = c.Close(websocket.StatusCode(code), parts[2])
			return
		}
		if kind == websocket.MessageText && text == "drop" {
			event(map[string]any{"event": "app_drop"})
			return
		}
		if err := c.Write(ctx, kind, data); err != nil {
			return
		}
	}
}

func listen() (net.Listener, int) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	return l, l.Addr().(*net.TCPAddr).Port
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	appL, appPort := listen()
	gwL, gwPort := listen()
	pageL, pagePort := listen()
	a := &authority{endpoint: "http://127.0.0.1:" + strconv.Itoa(appPort), grants: map[string]bool{}}
	key := os.Getenv("FIXTURE_KEY")
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{
		Authority: a, GrantAuthority: a, MaxMessageBytes: 1 << 20, CloseHandshakeTimeout: time.Second,
		Policies:       []gateway.AppPolicy{{TenantID: "tenant", Token: key, Apps: []string{"echo", "idle"}}},
		AllowedOrigins: []string{"http://localhost:" + strconv.Itoa(pagePort)},
	})
	if err != nil {
		panic(err)
	}
	page, err := os.ReadFile(os.Getenv("FIXTURE_PAGE"))
	if err != nil {
		panic(err)
	}
	pages := http.NewServeMux()
	pages.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(strings.ReplaceAll(string(page), "GATEWAY_PORT", strconv.Itoa(gwPort))))
	})
	// Stands in for the app's backend minting a grant through the control plane.
	pages.HandleFunc("/grant", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(a.mint()))
	})
	gw := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		proxy.ServeHTTP(rec, r)
		if rec.status != http.StatusSwitchingProtocols {
			event(map[string]any{"event": "gateway_refused", "status": rec.status, "path": r.URL.Path})
		}
	})
	servers := []*http.Server{
		{Handler: http.HandlerFunc(appServer), ReadHeaderTimeout: 5 * time.Second},
		{Handler: gw, ReadHeaderTimeout: 5 * time.Second},
		{Handler: pages, ReadHeaderTimeout: 5 * time.Second},
	}
	for i, l := range []net.Listener{appL, gwL, pageL} {
		go func() { _ = servers[i].Serve(l) }()
	}
	event(map[string]any{"event": "ready", "gateway_port": gwPort, "page_port": pagePort, "app_port": appPort})
	<-ctx.Done()
	shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	_ = proxy.Close(shutdown)
	for _, s := range servers {
		_ = s.Shutdown(shutdown)
	}
	event(map[string]any{"event": "stopped"})
}
