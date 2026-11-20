package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestTimelineMeasuresRepliesStallsAndFirstOutputOnce(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	at := func(ms int) time.Time { return base.Add(time.Duration(ms) * time.Millisecond) }
	var hooked []time.Duration
	tl := &relayTimeline{connected: base, onFirstOutput: func(d time.Duration) { hooked = append(hooked, d) }}
	tl.appMessage(at(120))     // greeting: first output 120 ms
	tl.clientMessage(at(1000)) // turn 1 starts
	tl.clientMessage(at(1050)) // more audio in the same turn: the start stays
	tl.appMessage(at(1400))    // reply 1: 400 ms
	tl.appMessage(at(1700))    // 300 ms pause mid-reply: a stall
	tl.appMessage(at(1750))
	tl.clientMessage(at(5000)) // the user thinks for 3 s: not a stall
	tl.appMessage(at(5250))    // reply 2: 250 ms
	got := tl.timing(true)
	if got.FirstOutputMS == nil || *got.FirstOutputMS != 120 || got.FirstResponseMS == nil || *got.FirstResponseMS != 400 {
		t.Fatalf("first output %v response %v", got.FirstOutputMS, got.FirstResponseMS)
	}
	if got.Replies != 2 || len(got.ReplyMS) != 2 || got.ReplyMS[0] != 400 || got.ReplyMS[1] != 250 {
		t.Fatalf("replies %d %v", got.Replies, got.ReplyMS)
	}
	if got.MaxStallMS == nil || *got.MaxStallMS != 300 || !got.Final {
		t.Fatalf("stall %v final %t", got.MaxStallMS, got.Final)
	}
	if len(hooked) != 1 || hooked[0] != 120*time.Millisecond {
		t.Fatalf("first output hook %v", hooked)
	}
	empty := (&relayTimeline{connected: base}).timing(false)
	if empty.FirstOutputMS != nil || empty.MaxStallMS != nil || empty.Replies != 0 {
		t.Fatalf("silent session %+v", empty)
	}
}

func TestTimelineKeepsABoundedNumberOfReplies(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	tl := &relayTimeline{connected: base}
	for i := range appcontrol.MaxRecordedReplies + 50 {
		tl.clientMessage(base.Add(time.Duration(i*10) * time.Millisecond))
		tl.appMessage(base.Add(time.Duration(i*10+5) * time.Millisecond))
	}
	got := tl.timing(true)
	if got.Replies != appcontrol.MaxRecordedReplies+50 || len(got.ReplyMS) != appcontrol.MaxRecordedReplies {
		t.Fatalf("replies %d kept %d", got.Replies, len(got.ReplyMS))
	}
}

// timingAuthority records what the gateway reports.
type timingAuthority struct {
	testAppAuthority
	tmu     sync.Mutex
	timings []appcontrol.SessionTiming
	order   []string
}

func (a *timingAuthority) RecordTiming(_ context.Context, _ appcontrol.Lease, t appcontrol.SessionTiming) error {
	a.tmu.Lock()
	defer a.tmu.Unlock()
	a.timings = append(a.timings, t)
	a.order = append(a.order, "timing")
	return nil
}

func (a *timingAuthority) Release(ctx context.Context, l appcontrol.Lease, reason string, touched bool) error {
	a.tmu.Lock()
	a.order = append(a.order, "release")
	a.tmu.Unlock()
	return a.testAppAuthority.Release(ctx, l, reason, touched)
}

// The gateway's numbers agree with what the client measures itself (P22-A4 acceptance), and
// the final measurement is kept before the session is released.
func TestGatewayTimingMatchesTheClientsOwnMeasurement(t *testing.T) {
	const think = 60 * time.Millisecond
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"opaque"}})
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			kind, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			time.Sleep(think) // the app "thinks", then answers
			if err := c.Write(r.Context(), kind, data); err != nil {
				return
			}
		}
	}))
	defer backend.Close()
	a := &timingAuthority{testAppAuthority: testAppAuthority{endpoint: backend.URL, idle: 2 * time.Second, max: 10 * time.Second}}
	proxy, err := NewAppProxy(AppProxyConfig{Authority: a, Policies: []AppPolicy{{TenantID: "tenant", Token: strings.Repeat("s", 32), Apps: []string{"echo"}}}, MaxMessageBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	c := dialApp(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var clientMS []int
	for range 5 {
		sent := time.Now()
		if err := c.Write(ctx, websocket.MessageText, []byte("turn")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.Read(ctx); err != nil {
			t.Fatal(err)
		}
		clientMS = append(clientMS, int(time.Since(sent).Round(time.Millisecond)/time.Millisecond)) // rounded like the gateway
	}
	_ = c.Close(websocket.StatusNormalClosure, "done")
	waitAppRelease(t, &a.testAppAuthority)
	a.tmu.Lock()
	defer a.tmu.Unlock()
	if len(a.order) < 2 || a.order[len(a.order)-1] != "release" || a.order[len(a.order)-2] != "timing" {
		t.Fatalf("final timing not kept before release: %v", a.order)
	}
	final := a.timings[len(a.timings)-1]
	if !final.Final || final.Replies != 5 || len(final.ReplyMS) != 5 {
		t.Fatalf("final %+v", final)
	}
	// Stated error: the gateway sits between client and app, so its reply time is at most the
	// client's and short of it by no more than the two network hops (well under 25 ms here).
	for i, gw := range final.ReplyMS {
		if gw > clientMS[i] || clientMS[i]-gw > 25 || gw < int(think/time.Millisecond)-1 {
			t.Fatalf("reply %d: gateway %d ms, client %d ms", i, gw, clientMS[i])
		}
	}
	if final.FirstOutputMS == nil || final.FirstResponseMS == nil || *final.FirstResponseMS != final.ReplyMS[0] {
		t.Fatalf("first output %v response %v", final.FirstOutputMS, final.FirstResponseMS)
	}
}
