// Command webrtc-media is the CPU media fixture for WebRTC acceptance (CORE-03e). It is an
// ordinary customer app: app-owned WebSocket signaling on /signal, one VP8 video track, and a
// "control" data channel whose "red" or "blue" message switches the color of the video.
//
// It runs ICE lite on the platform-declared UDP port and advertises only the platform-supplied
// address and port (SEMA_WEBRTC_ADVERTISED_ADDRESS/PORT). It never initiates connectivity
// checks, so it works behind the platform's egress-isolated forwarder, which only returns
// datagrams to peers that sent first. Not a model adapter.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/ivfreader"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

var (
	//go:embed red.ivf
	redIVF []byte
	//go:embed blue.ivf
	blueIVF []byte
)

const frameInterval = 100 * time.Millisecond

type signal struct {
	Type string `json:"type"`
	SDP  string `json:"sdp,omitempty"`
}

type fixture struct {
	api        *webrtc.API
	address    string
	port       int
	frames     map[string][][]byte
	residentMu sync.Mutex
	resident   residentSession
}

func main() {
	icePort, err1 := strconv.Atoi(os.Getenv("SEMA_WEBRTC_ICE_UDP_PORT"))
	advPort, err2 := strconv.Atoi(os.Getenv("SEMA_WEBRTC_ADVERTISED_PORT"))
	address := os.Getenv("SEMA_WEBRTC_ADVERTISED_ADDRESS")
	if err1 != nil || err2 != nil || net.ParseIP(address) == nil {
		log.Fatal("webrtc-media: the platform WebRTC launch values are required")
	}
	f, err := newFixture(icePort, address, advPort)
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /signal", f.signal)
	mux.HandleFunc("POST "+appcontrol.ResidentControlPath, f.lifecycle)
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("webrtc-media: http :%s ice udp :%d advertised %s:%d", port, icePort, address, advPort)
	server := &http.Server{Addr: ":" + port, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(server.ListenAndServe())
}

func newFixture(icePort int, address string, advPort int) (*fixture, error) {
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{Port: icePort})
	if err != nil {
		return nil, fmt.Errorf("webrtc-media: ICE port: %w", err)
	}
	settings := webrtc.SettingEngine{}
	settings.SetLite(true)
	settings.SetICEUDPMux(webrtc.NewICEUDPMux(nil, udp))
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	frames := map[string][][]byte{}
	for color, raw := range map[string][]byte{"red": redIVF, "blue": blueIVF} {
		list, err := readIVF(raw)
		if err != nil {
			return nil, err
		}
		frames[color] = list
	}
	return &fixture{api: webrtc.NewAPI(webrtc.WithSettingEngine(settings)), address: address, port: advPort, frames: frames}, nil
}

func readIVF(raw []byte) ([][]byte, error) {
	reader, _, err := ivfreader.NewWith(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	var frames [][]byte
	for {
		frame, _, err := reader.ParseNextFrame()
		if errors.Is(err, io.EOF) {
			return frames, nil
		}
		if err != nil {
			return nil, err
		}
		frames = append(frames, frame)
	}
}

// signal answers one offer per WebSocket. The session lasts as long as the signaling socket.
func (f *fixture) signal(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get(appcontrol.ResidentSessionHeader)
	var epoch int64
	if id != "" {
		epoch, _ = strconv.ParseInt(r.Header.Get(appcontrol.ResidentEpochHeader), 10, 64)
		done := f.openResident(id, epoch)
		if done == nil {
			http.Error(w, "stale attachment", http.StatusConflict)
			return
		}
		defer close(done)
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	_, data, err := conn.Read(ctx)
	var offer signal
	if err != nil || json.Unmarshal(data, &offer) != nil || offer.Type != "offer" {
		_ = conn.Close(websocket.StatusPolicyViolation, "expected an offer")
		return
	}
	pc, err := f.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return
	}
	defer func() { _ = pc.Close() }()
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8}, "video", "fixture")
	if err != nil {
		return
	}
	if _, err := pc.AddTrack(track); err != nil {
		return
	}
	var color atomic.Value
	color.Store("red")
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		dc.OnMessage(func(msg webrtc.DataChannelMessage) {
			want := string(msg.Data)
			if id != "" {
				want = f.residentColor(id, epoch, want)
			}
			if _, ok := f.frames[want]; ok {
				color.Store(want)
				_ = dc.SendText("ack:" + want)
			}
		})
	})
	pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		log.Printf("webrtc-media: ICE %s", state)
	})
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer.SDP}); err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, "invalid offer")
		return
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		return
	}
	<-gathered
	sdp := f.advertiseOnly(pc.LocalDescription().SDP)
	reply, _ := json.Marshal(signal{Type: "answer", SDP: sdp})
	if err := conn.Write(ctx, websocket.MessageText, reply); err != nil {
		return
	}
	// MEDIA_OUTLIVES_SIGNALING=1 keeps streaming for 30 s after signaling closes, so a test can
	// prove that the platform, not the app, stops media when the session ends.
	media, stop := context.WithCancel(context.Background())
	defer stop()
	go f.stream(media, track, &color)
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			break
		}
	}
	if id == "" && os.Getenv("MEDIA_OUTLIVES_SIGNALING") == "1" {
		select {
		case <-time.After(30 * time.Second):
		case <-pcFailed(pc):
		}
	}
}

// pcFailed closes when the peer connection fails or closes.
func pcFailed(pc *webrtc.PeerConnection) <-chan struct{} {
	done := make(chan struct{})
	var once sync.Once
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			once.Do(func() { close(done) })
		}
	})
	return done
}

// advertiseOnly replaces every gathered candidate with the platform-advertised one.
func (f *fixture) advertiseOnly(sdp string) string {
	var out []string
	added := false
	for _, line := range strings.Split(sdp, "\r\n") {
		if strings.HasPrefix(line, "a=candidate:") {
			if !added {
				out = append(out, fmt.Sprintf("a=candidate:1 1 udp 2130706431 %s %d typ host", f.address, f.port))
				added = true
			}
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\r\n")
}

func (f *fixture) stream(ctx context.Context, track *webrtc.TrackLocalStaticSample, color *atomic.Value) {
	ticker := time.NewTicker(frameInterval)
	defer ticker.Stop()
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		frames := f.frames[color.Load().(string)]
		if err := track.WriteSample(media.Sample{Data: frames[i%len(frames)], Duration: frameInterval}); err != nil {
			return
		}
	}
}
