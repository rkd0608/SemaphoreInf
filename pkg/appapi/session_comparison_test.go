package appapi

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5" //nolint:depguard // integration fixture verifies session lineage and usage

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/workerlink"
)

const comparisonSamples = 100
const comparisonWarmup = 5

type sessionComparisonSample struct {
	Index      int     `json:"index"`
	Session    string  `json:"session_id,omitempty"`
	ConnectMS  float64 `json:"connect_ms"`
	EchoMS     float64 `json:"echo_ms"`
	TTFTMS     float64 `json:"ttft_ms,omitempty"`
	Events     int     `json:"events,omitempty"`
	CompleteMS float64 `json:"complete_ms,omitempty"`
}

func TestPgDockerSessionPathComparison(t *testing.T) {
	binary, evidence := os.Getenv("SEMA_TEST_APP_BINARY"), os.Getenv("SEMA_CAPACITY_EVIDENCE_DIR")
	if binary == "" || os.Getenv("SEMA_TEST_DOCKER") != "1" || os.Getenv("SEMA_TEST_CAPACITY_COLLECTOR") != "1" || evidence == "" {
		t.Skip("requires the prepared CPU rehearsal")
	}
	for _, protocol := range []string{"websocket", "http_stream"} {
		for _, mode := range []string{"dial", "link"} {
			t.Run(protocol+"/"+mode, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
				defer cancel()
				var addresses []string
				var listener net.Listener
				if mode == "link" {
					var err error
					listener, err = net.Listen("tcp", "127.0.0.1:0")
					if err != nil {
						t.Fatal(err)
					}
					defer listener.Close()
					addresses = []string{listener.Addr().String()}
				}
				f := newHostedArtifactFixture(t, ctx, addresses...)
				spec, proof := preparedEchoSpec(t, []byte("session comparison"))
				spec.Recycle = "reuse"
				if protocol == "http_stream" {
					spec.Protocol = "http_stream"
					spec.Path = "/events"
					spec.Probe = nil
					spec.Command = []string{"python", "-u", "-c", comparisonSSEServer}
				}
				artifact := f.uploadArtifact(spec.Name, *spec.Artifacts, []byte("session comparison"))
				var deployed appdir.OrgApp
				f.request("PUT", "/v1/orgs/"+f.org.ID+"/apps/"+spec.Name, f.writer.Token,
					map[string]any{"spec": spec, "image_proof": proof, "artifact_id": artifact.ID}, &deployed, 200)
				certPEM, keyPEM := (&preparedReadinessCheck{t: t, authority: f.ingressAuthority}).gatewayPEM()
				credential, err := ingress.NewGatewayClient(f.ingressCA, certPEM, keyPEM)
				if err != nil {
					t.Fatal(err)
				}
				defer credential.Close()
				if mode == "link" {
					cert, err := tls.X509KeyPair(certPEM, keyPEM)
					if err != nil {
						t.Fatal(err)
					}
					roots := x509.NewCertPool()
					if !roots.AppendCertsFromPEM(f.ingressCA) {
						t.Fatal("invalid ingress CA")
					}
					links, err := workerlink.NewGateway(workerlink.GatewayConfig{Certificate: cert, Roots: roots,
						Live: func(ctx context.Context, identity string) error {
							allocation, epoch, ok := ingress.ParseWorkerIdentity(identity)
							if !ok {
								return errors.New("invalid worker identity")
							}
							return f.store.PreparedWorkerEpochLive(ctx, allocation, epoch)
						}})
					if err != nil {
						t.Fatal(err)
					}
					defer links.Close()
					go func() { _ = links.Serve(listener) }()
					credential.UseLinks(links.Dial)
				}
				api := httptest.NewServer(f.server.Handler())
				defer api.Close()
				job := f.prepareWithCompiledJob(binary, api.URL, spec.Name, deployed.ActiveRevision)
				provider := newLocalProcessProvider(t, ctx, binary, api.URL)
				provider.linkMode = mode == "link"
				allocator, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{Store: f.store, Provider: provider,
					Cluster: "session-" + mode, ID: "session-controller-" + mode, TTL: 10 * time.Minute})
				if err != nil {
					t.Fatal(err)
				}
				db, err := pgx.Connect(ctx, f.dsn)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
				gw := startTestGateway(t, ctx, f.store, credential, fleetGatewayID)
				defer gw.close()
				r := &realFleet{t: t, ctx: ctx, f: f, db: db, provider: provider, alloc: allocator, app: spec.Name, gw: gw,
					cfg: appdir.ScalerConfig{Allocator: allocator, MaxAllocations: 1, IdleAfter: time.Hour, StaleGrace: 2 * time.Minute}}
				r.scale(appdir.ScaleReport{Allocated: 1})
				allocation := r.allocation(deployed.ActiveRevision)
				replica, generation := r.waitServing(allocation, 0)
				worker := provider.worker(allocation)
				if mode == "link" {
					connection, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(worker.ingressPort)), time.Second)
					if err == nil {
						_ = connection.Close()
						t.Fatal("link worker opened its ingress port")
					}
				}
				issuer, err := f.store.IssueOrgAppSessionKey(ctx, f.owner, f.org.ID, spec.Name, "session comparison", 600)
				if err != nil {
					t.Fatal(err)
				}
				measure := func(index int, direct bool) sessionComparisonSample {
					t.Helper()
					if protocol == "http_stream" {
						return r.measureStream(index, direct, issuer.Token, worker.port)
					}
					var conn *websocket.Conn
					var id string
					var started time.Time
					if direct {
						started = time.Now()
						conn, _, err = websocket.Dial(ctx, "ws://127.0.0.1:"+strconv.Itoa(worker.port)+spec.Path, nil)
						if err != nil {
							t.Fatal(err)
						}
					} else {
						grant, err := f.store.IssueSessionGrant(ctx, issuer.Token, f.org.ID, spec.Name, 30)
						if err != nil {
							t.Fatal(err)
						}
						started = time.Now()
						conn, id = gw.dialSession(t, ctx, spec.Name, grant.Token)
					}
					connected := time.Now()
					requireEcho(t, ctx, conn, "session-comparison")
					echoed := time.Now()
					if direct {
						if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
							t.Fatal(err)
						}
					} else {
						r.endSession(conn, id)
					}
					return sessionComparisonSample{Index: index, Session: id, ConnectMS: float64(connected.Sub(started)) / float64(time.Millisecond), EchoMS: float64(echoed.Sub(connected)) / float64(time.Millisecond)}
				}
				direct, platform := []sessionComparisonSample{}, []sessionComparisonSample{}
				for index := -comparisonWarmup; index < comparisonSamples; index++ {
					var d, p sessionComparisonSample
					if index%2 == 0 {
						d = measure(index, true)
						p = measure(index, false)
					} else {
						p = measure(index, false)
						d = measure(index, true)
					}
					if index >= 0 {
						direct = append(direct, d)
						platform = append(platform, p)
					}
				}
				var settled int
				if err := db.QueryRow(ctx, `SELECT count(*) FROM app_sessions s JOIN app_usage u USING(session_id)
WHERE s.allocation_id=$1 AND s.replica_id=$2 AND s.generation=$3 AND s.state='ended'
AND u.replica_id=s.replica_id AND u.started_at=s.started_at AND u.ended_at=s.ended_at`, allocation, replica, generation).Scan(&settled); err != nil || settled != comparisonSamples+comparisonWarmup {
					t.Fatalf("comparison sessions did not settle with their pinned usage: %d %v", settled, err)
				}
				if _, current := r.waitServing(allocation, 0); current != generation {
					t.Fatal("reuse cohort changed generation")
				}
				st, err := f.store.PreparedWorkerStatus(ctx, allocation)
				if err != nil {
					t.Fatal(err)
				}
				result := map[string]any{"mode": mode, "protocol": protocol, "samples": comparisonSamples, "warmup": comparisonWarmup,
					"organization": f.org.ID, "app_id": deployed.AppID, "revision_id": deployed.ActiveRevision,
					"artifact_id": job.ArtifactSHA256, "image": spec.Image, "spec_sha256": deployed.SpecSHA256,
					"allocation_id": allocation, "replica_id": replica, "generation": generation, "worker": st,
					"direct": direct, "platform": platform, "settled_usage_rows": settled,
					"direct_transport": "loopback plaintext WebSocket", "platform_transport": "loopback gateway WebSocket with authenticated worker ingress"}
				if protocol == "http_stream" {
					result["direct_transport"] = "loopback plaintext HTTP stream"
					result["platform_transport"] = "loopback gateway HTTP stream with authenticated worker ingress"
				}
				raw, err := json.MarshalIndent(result, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(evidence, "session-comparison-"+protocol+"-"+mode+".json"), append(raw, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
				f.request("POST", "/v1/operator/allocations/"+allocation+"/release", admin, nil, nil, 202)
				r.scaleUntilReleased(appdir.ScaleReport{ReleasedOperator: 1})
				r.requireConfirmedStop(allocation, "confirmed")
			})
		}
	}
}

// This weights-free workload emits three known events with delayed first output.
const comparisonSSEServer = `
import os, time, socket
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class Stream(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def setup(self):
        super().setup()
        self.connection.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
    def log_message(self, *args): pass
    def do_GET(self):
        self.send_response(200 if self.path == "/health" else 404)
        self.send_header("Content-Length", "2")
        self.end_headers()
        self.wfile.write(b"ok")
    def do_POST(self):
        body = b""
        if self.headers.get("Transfer-Encoding", "").lower() == "chunked":
            while True:
                size = int(self.rfile.readline(128).strip(), 16)
                if size < 0 or len(body) + size > 64:
                    self.send_error(413)
                    return
                if not size:
                    if self.rfile.readline(128) != b"\r\n":
                        self.send_error(400)
                        return
                    break
                body += self.rfile.read(size)
                if self.rfile.read(2) != b"\r\n":
                    self.send_error(400)
                    return
        else:
            size = int(self.headers.get("Content-Length", "0"))
            if size < 0 or size > 64:
                self.send_error(413)
                return
            body = self.rfile.read(size)
        if self.path != "/events" or body != b"fixture-request":
            self.send_error(400)
            return
        chunks = [b"data: one\n\n", b"data: two\n\n", b"data: three\n\n"]
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Content-Length", str(sum(map(len, chunks))))
        self.end_headers()
        self.wfile.flush()
        for chunk in chunks:
            time.sleep(.01)
            self.wfile.write(chunk)
            self.wfile.flush()
ThreadingHTTPServer(("0.0.0.0", int(os.environ["PORT"])), Stream).serve_forever()
`

func (r *realFleet) measureStream(index int, direct bool, issuer string, port int) sessionComparisonSample {
	r.t.Helper()
	endpoint := "http://127.0.0.1:" + strconv.Itoa(port) + "/events"
	var token string
	if !direct {
		grant, err := r.f.store.IssueSessionGrant(r.ctx, issuer, r.f.org.ID, r.app, 30)
		if err != nil {
			r.t.Fatal(err)
		}
		token = grant.Token
		endpoint = "http://" + r.gw.addr + "/v1/apps/" + r.app + "/stream/events"
	}
	req, err := http.NewRequestWithContext(r.ctx, http.MethodPost, endpoint, strings.NewReader("fixture-request"))
	if err != nil {
		r.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	started := time.Now()
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	headers := time.Now()
	if response.StatusCode != 200 || response.Header.Get("Content-Type") != "text/event-stream" {
		r.t.Fatalf("stream refused: %d", response.StatusCode)
	}
	result := sessionComparisonSample{Index: index, Session: response.Header.Get("X-Semaphore-Session-ID"), ConnectMS: float64(headers.Sub(started)) / float64(time.Millisecond)}
	reader := bufio.NewReader(response.Body)
	for i, want := range []string{"data: one\n", "data: two\n", "data: three\n"} {
		line, err := reader.ReadString('\n')
		if err != nil || line != want {
			r.t.Fatalf("SSE event %d: %q %v", i, line, err)
		}
		if i == 0 {
			result.TTFTMS = float64(time.Since(started)) / float64(time.Millisecond)
		}
		if line, err = reader.ReadString('\n'); err != nil || line != "\n" {
			r.t.Fatalf("SSE delimiter: %q %v", line, err)
		}
		result.Events++
	}
	if trailing, err := io.ReadAll(reader); err != nil || len(trailing) != 0 {
		r.t.Fatalf("SSE tail %q %v", trailing, err)
	}
	if err := response.Body.Close(); err != nil {
		r.t.Fatal(err)
	}
	result.CompleteMS = float64(time.Since(started)) / float64(time.Millisecond)
	if result.TTFTMS < 10 || result.CompleteMS < 30 || result.CompleteMS-result.TTFTMS < 5 {
		r.t.Fatalf("stream output timing lost its delay: %+v", result)
	}
	if direct {
		if result.Session != "" {
			r.t.Fatal("direct stream acquired a platform session")
		}
	} else {
		if result.Session == "" {
			r.t.Fatal("platform stream lacks session identity")
		}
		r.waitSessionSettlement(result.Session)
	}
	return result
}
