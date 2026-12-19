package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appauth"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/metrics"
	"github.com/semaphoreinf/platform/pkg/provider/ec2prov"
	"github.com/semaphoreinf/platform/pkg/provider/nebiusprov"
	"github.com/semaphoreinf/platform/pkg/provider/workerboot"
)

// runPreparedWorker is the trusted guest bootstrap for one prepared allocation. It holds only
// the control-plane URL (SEMA_API_URL) and the allocation's enrollment credential, never a
// database or generic agent credential. With --enroll-stdio it enrolls itself through the
// trusted operator relay; otherwise it reads an already redeemed SEMA_WORKER_ARTIFACT_TOKEN.
// Every join starts a new epoch, verifies the exact bundle for that epoch, and only then lets
// the agent loop claim and start the one exact CPU replica.
// verifiedHost asks for the address the control plane verified at enrollment (ADR-104).
const verifiedHost = "verified"

func runPreparedWorker(args []string) error {
	flags := flag.NewFlagSet("sema-app prepared-worker", flag.ContinueOnError)
	allocation := flags.String("allocation", "", "enrolled worker allocation ID")
	root := flags.String("artifact-root", "", "existing private worker artifact store")
	advertise := flags.String("advertise-host", "127.0.0.1", `host gateways use to reach the replica, or "verified" for the address the control plane observed at enrollment (workers behind 1:1 NAT)`)
	listen := flags.String("listen-host", "", "address the ingress listens on (default: --advertise-host; 0.0.0.0 behind 1:1 NAT)")
	basePort := flags.Int("base-port", 0, "loopback-published port of the replica slot")
	ingressPort := flags.Int("ingress-port", 0, "mutual TLS ingress port gateways dial on --advertise-host")
	workerPath := flags.String("worker-path", workerPathDial, `how gateways reach this worker: "dial" listens on --ingress-port; "link" opens outbound links to gateways discovered on join (ADR-120)`)
	linkGateways := flags.String("worker-link-gateways", os.Getenv("SEMA_WORKER_LINK_GATEWAYS"), "optional link-mode override for gateway discovery: comma-separated host:port addresses")
	icePort := flags.Int("ice-udp-port", 0, "UDP port published on --advertise-host for a WebRTC app's ICE (0: WebRTC apps refused)")
	ttl := flags.Duration("ttl", 10*time.Second, "agent lease, between 1s and 5m")
	servingCheck := flags.String("serving-check", string(appdir.ServingCheckLocal), `how the ingress confirms the serving replica: "directory" asks the control plane per request; "local" answers from the agent's own serving set (ADR-117)`)
	enroll := flags.Bool("enroll-stdio", false, "enroll through the operator relay on stdin and stdout (manual recovery)")
	self := flags.Bool("enroll-self", false, "enroll by claiming a challenge with the provider identity (ADR-091)")
	enrollTimeout := flags.Duration("enroll-timeout", defaultEnrollTimeout, "how long the worker keeps retrying enrollment before exiting; providers with a longer startup grace pass more (the platform's dead-start bound still governs replacement)")
	identity := flags.String("identity", "ec2", "enrollment identity proof: ec2, nebius, or local-test (numeric loopback API only)")
	providerRef := flags.String("provider-ref", "", "local-test identity: the provider reference this worker runs as")
	gpuProfile := flags.String("gpu-profile", "", "pinned single-GPU runtime profile JSON; the worker verifies it before taking the allocation")
	metricsListen := flags.String("metrics-listen", "", "serve Prometheus metrics on this loopback or private IP:port (off when empty)")
	var slotLimits slotLimitFlags
	slotLimits.register(flags)
	requireRemap := flags.Bool("require-userns-remap", false, "require verified Docker user namespace isolation and init before serving")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	base := strings.TrimRight(os.Getenv("SEMA_API_URL"), "/")
	gpuSlot := gpuSlotLayout(nil, nil)
	if *allocation == "" || base == "" {
		return errors.New("prepared-worker requires --allocation and SEMA_API_URL")
	}
	if *ttl < time.Second || *ttl > 5*time.Minute {
		return errors.New("prepared-worker lease must be between 1s and 5m")
	}
	if *advertise == "" || *basePort < 1 || *basePort > 65535 || *ingressPort < 1 || *ingressPort > 65535 || *ingressPort == *basePort {
		return errors.New("prepared-worker requires --advertise-host, and distinct valid --base-port and --ingress-port")
	}
	switch *workerPath {
	case workerPathDial, workerPathLink:
	default:
		return fmt.Errorf("--worker-path must be %q or %q", workerPathDial, workerPathLink)
	}
	// From here on, WARN and ERROR lines are kept and sent once the worker has joined.
	agentLog, restoreLog := installAgentLogTee()
	defer restoreLog()
	if *requireRemap || *gpuProfile != "" {
		// Before enrolling: a worker that cannot isolate container root must never take an
		// allocation (CORE-02c, ADR-069), and a GPU worker that cannot serve its pinned
		// profile — exact runtime, its exact device set, container exposure — must not either
		// (R7, Plan 38).
		profile, err := readWorkerGPUProfile(*gpuProfile)
		if err != nil {
			return err
		}
		slog.Info("worker boot stage", "stage", "runtime-verify", "status", "started")
		devices, err := verifyWorkerRuntimeWithRetry(context.Background(), profile)
		if err != nil {
			slog.Error("worker boot stage", "stage", "runtime-verify", "status", "failed", "error", err)
			return err
		}
		slog.Info("worker boot stage", "stage", "runtime-verify", "status", "ok", "gpus", gpuUUIDs(devices))
		gpuSlot = gpuSlotLayout(profile, devices)
	}
	registry := metrics.NewRegistry()
	var agentMetrics *appdir.AgentMetrics
	if *metricsListen != "" {
		var err error
		if agentMetrics, err = appdir.NewAgentMetrics(registry); err != nil {
			return err
		}
	}
	_, stopMetrics, err := serveProcessMetrics(*metricsListen, registry)
	if err != nil {
		return err
	}
	defer func() {
		if err := stopMetrics(); err != nil {
			slog.Warn("metrics server did not stop cleanly", "error", err)
		}
	}()
	client, err := preparedWorkerHTTPClient(base)
	if err != nil {
		slog.Error("worker boot stage", "stage", "http-client", "status", "failed", "error", err)
		return err
	}
	slog.Info("worker boot stage", "stage", "http-client", "status", "ok")
	store, err := appartifact.OpenLocal(*root)
	if err != nil {
		return err
	}
	// A worker without a usable cache directory starts every replica without a cache.
	cacheRoot, err := startupCacheRoot(*root)
	if err != nil {
		slog.Warn("startup cache disabled", "error", err)
		cacheRoot = ""
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	token := os.Getenv("SEMA_WORKER_ARTIFACT_TOKEN")
	if *enroll || *self {
		if token != "" || (*enroll && *self) {
			return errors.New("enroll with one of --enroll-stdio or --enroll-self, without SEMA_WORKER_ARTIFACT_TOKEN")
		}
		prover, err := workerIdentityProver(*identity, *providerRef, base)
		if err != nil {
			return err
		}
		enrollCtx, cancel := context.WithTimeout(ctx, *enrollTimeout)
		slog.Info("worker boot stage", "stage", "enroll", "status", "started", "timeout", *enrollTimeout)
		var credential appdir.WorkerCredential
		if *self {
			credential, err = enrollWorkerSelf(enrollCtx, client, base, *allocation, prover, time.Second)
		} else {
			credential, err = enrollWorkerOverRelay(enrollCtx, client, base, *allocation, prover, os.Stdin, os.Stdout)
		}
		cancel()
		if err != nil {
			slog.Error("worker boot stage", "stage", "enroll", "status", "failed", "error", err)
			return fmt.Errorf("worker enrollment: %w", err)
		}
		slog.Info("worker boot stage", "stage", "enroll", "status", "ok")
		token = credential.Token
		if *advertise == verifiedHost {
			if credential.RouteHost == "" {
				return errors.New("worker enrollment returned no verified address to advertise")
			}
			*advertise = credential.RouteHost
		}
	} else if token == "" || *identity != "ec2" || *providerRef != "" || *advertise == verifiedHost {
		return errors.New("prepared-worker needs SEMA_WORKER_ARTIFACT_TOKEN, --enroll-self or --enroll-stdio (and enrollment for --advertise-host verified)")
	}
	if *listen == "" {
		*listen = *advertise
	}
	var directory *appapi.PreparedWorkerClient
	serving, err := preparedServingSet(appdir.ServingCheck(*servingCheck), *ttl)
	if err != nil {
		return err
	}
	front, err := ingress.NewWorker(*basePort, func(ctx context.Context, replica string, generation int64) error {
		if serving != nil {
			return serving.Serving(ctx, replica, generation)
		}
		return directory.Serving(ctx, replica, generation)
	})
	if err != nil {
		return err
	}
	var stopIngress func()
	var setLinkGateways func(string, []string) error
	if *workerPath == workerPathLink {
		gateways := splitGateways(*linkGateways)
		links, stop, err := serveWorkerLinks(ctx, gateways, front)
		if err != nil {
			return err
		}
		stopIngress = stop
		if len(gateways) == 0 {
			setLinkGateways = links.SetEpochGateways
		}
	} else {
		stopIngress, err = serveWorkerIngress(net.JoinHostPort(*listen, strconv.Itoa(*ingressPort)), front)
		if err != nil {
			return err
		}
	}
	defer stopIngress()
	// Nebius workers pull placement mirrors with their VM's own service account token.
	var placementAuth agent.PlacementRegistryAuth
	if *identity == "nebius" {
		placementAuth = agent.NebiusRegistryAuth(agent.NebiusMetadataToken)
	}
	// The image pull starts with the weight download instead of after it (ADR-150).
	prefetch := agent.NewImagePrefetch(placementAuth, workerImagePullReporter(*allocation, token))
	directory, err = appapi.NewPreparedWorkerClientWith(base, *allocation, token, appapi.PreparedWorkerOptions{
		HTTP: client, Ingress: front, SetLinkGateways: setLinkGateways,
		BeforeLeave: func(ctx context.Context) {
			// Leaving ends the epoch, after which the API refuses its log lines.
			flush, cancel := context.WithTimeout(ctx, agentLogFinalFlush)
			defer cancel()
			agentLog.flush(flush, directory.ShipAgentLog)
		},
		AfterJoin: func(joinCtx context.Context, _ appdir.Member) error {
			// Downloads only when the local bundle is absent; otherwise rechecks every file.
			// The prefetch outlives the join: it belongs to the worker process.
			_, err := prepareWorkerArtifact(joinCtx, store, *allocation, token, func(image *appspec.ResolvedImage, source string) {
				prefetch.Start(ctx, image, source)
			})
			return err
		},
	})
	if err != nil {
		return err
	}
	stopAgentLog := shipAgentLog(agentLog, directory.ShipAgentLog)
	defer stopAgentLog()
	limits, err := agentSlotLimits(ctx, slotLimits, gpuSlot)
	if err != nil {
		slog.Error("prepared worker container limits", "allocation_id", *allocation, "error", err)
		return fmt.Errorf("prepared-worker container limits: %w", err)
	}
	err = runAgent(ctx, directory, nil, *allocation, *advertise, agentPorts{base: *basePort, claim: *ingressPort, iceBase: *icePort}, true, gpuSlot, *ttl, store, agentMetrics, limits, placementAuth, serving, prefetch, cacheRoot)
	if err != nil && ctx.Err() == nil {
		// Logged, not only returned, so the deferred final flush carries it off the machine.
		slog.Error("prepared worker stopped", "allocation_id", *allocation, "error", err)
	}
	return err
}

// preparedServingSet builds the local serving set for --serving-check=local (ADR-117), or nil
// for the directory check. Its answers expire after three agent ticks (the agent ticks every
// TTL/4), the staleness watchdog.
func preparedServingSet(check appdir.ServingCheck, ttl time.Duration) (*appdir.ServingSet, error) {
	switch check {
	case appdir.ServingCheckDirectory:
		return nil, nil
	case appdir.ServingCheckLocal:
		return appdir.NewServingSet(3 * (ttl / 4))
	default:
		return nil, fmt.Errorf("--serving-check must be %q or %q", appdir.ServingCheckDirectory, appdir.ServingCheckLocal)
	}
}

// gpuSlotLayout is the prepared worker's one slot, built only from the preflight's attested
// inventory: the platform type from the pinned profile and every attested device, as one
// replica's GPU set (Plan 38). A CPU worker keeps one plain slot, as before.
func gpuSlotLayout(profile *workerGPUProfile, devices []workerGPU) []slotPlan {
	if profile == nil {
		return []slotPlan{{}}
	}
	return []slotPlan{{slot: appdir.Slot{GPUType: profile.GPUType, GPUCount: len(devices)}, gpus: gpuUUIDs(devices)}}
}

func gpuUUIDs(devices []workerGPU) []string {
	uuids := make([]string, len(devices))
	for i, device := range devices {
		uuids[i] = device.UUID
	}
	return uuids
}

// serveWorkerIngress accepts only TLS 1.3 gateway clients. Until the first join installs an
// epoch certificate, every handshake fails.
func serveWorkerIngress(address string, front *ingress.Worker) (func(), error) {
	listener, err := tls.Listen("tcp", address, front.TLSConfig())
	if err != nil {
		return nil, err
	}
	server := &http.Server{Handler: front, ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = server.Serve(listener) }()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}, nil
}

func preparedWorkerHTTPClient(base string) (*http.Client, error) {
	if appauth.HTTPSOrigin(base) {
		return hostedHTTPClient(), nil
	}
	client, err := localOrganizationHTTPClient(base)
	if err != nil {
		return nil, errors.New("prepared-worker requires HTTPS or numeric loopback SEMA_API_URL")
	}
	client.Timeout = 30 * time.Second
	return client, nil
}

// workerProver signs the provider half of an enrollment challenge. It must refuse a challenge
// that names another provider resource than the one it runs as.
type workerProver interface {
	Prove(context.Context, appdir.WorkerChallenge) (string, error)
	// Ref is the provider resource this worker runs as (an EC2 instance ID).
	Ref(context.Context) (string, error)
}

var workerProvers = map[string]func(ref, base string) (workerProver, error){
	"cloud-credential": func(ref, _ string) (workerProver, error) {
		if ref != "" {
			return nil, errors.New("cloud worker reference comes from its private launch binding")
		}
		return workerboot.NewIdentity(os.Getenv("SEMA_CLOUD_LAUNCH_CREDENTIAL_FILE"), os.Getenv("SEMA_CLOUD_PROVIDER_REF_FILE"))
	},
	"ec2": func(ref, _ string) (workerProver, error) {
		if ref != "" {
			return nil, errors.New("--provider-ref applies only to the local-test identity")
		}
		return ec2prov.NewInstanceIdentity(), nil
	},
	"nebius": func(ref, _ string) (workerProver, error) {
		if ref != "" {
			return nil, errors.New("--provider-ref applies only to the local-test identity")
		}
		return nebiusprov.NewInstanceIdentity(os.Getenv("SEMA_NEBIUS_LAUNCH_CREDENTIAL_FILE"))
	},
	"local-test": func(ref, base string) (workerProver, error) {
		if _, err := localOrganizationHTTPClient(base); err != nil || ref == "" {
			return nil, errors.New("the local-test identity requires --provider-ref and a numeric loopback SEMA_API_URL")
		}
		return localTestProver(ref), nil
	},
}

func workerIdentityProver(kind, ref, base string) (workerProver, error) {
	factory := workerProvers[kind]
	if factory == nil {
		return nil, errors.New("unknown worker identity method")
	}
	return factory(ref, base)
}

// localTestProver matches the control plane's local fixture verifier. It carries no
// authority: a hosted control plane verifies the provider's own identity instead.
type localTestProver string

func (p localTestProver) Ref(context.Context) (string, error) { return string(p), nil }

func (p localTestProver) Prove(_ context.Context, q appdir.WorkerChallenge) (string, error) {
	if q.ProviderRef != string(p) {
		return "", errors.New("worker challenge names another provider resource")
	}
	return string(p), nil
}

type workerRelayRequest struct {
	Allocation string `json:"allocation_id"`
	PublicKey  string `json:"public_key"`
}

// enrollWorkerOverRelay generates the worker key in memory and writes only its public half
// for the trusted operator, which creates the challenge and relays it back. The worker checks
// that the challenge names its own allocation and key, signs it, adds the provider proof and
// redeems the one-use challenge. The private key and credential never leave this process.
func enrollWorkerOverRelay(ctx context.Context, client *http.Client, base, allocation string, prover workerProver,
	in io.Reader, out io.Writer,
) (appdir.WorkerCredential, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return appdir.WorkerCredential{}, err
	}
	defer clear(private)
	encoded := base64.RawURLEncoding.EncodeToString(public)
	if err := json.NewEncoder(out).Encode(workerRelayRequest{Allocation: allocation, PublicKey: encoded}); err != nil {
		return appdir.WorkerCredential{}, err
	}
	q, err := readRelayedChallenge(ctx, in)
	if err != nil {
		return appdir.WorkerCredential{}, err
	}
	return redeemWorkerChallenge(ctx, client, base, allocation, prover, private, encoded, q)
}

// redeemWorkerChallenge checks that the challenge names this allocation and key, signs it,
// adds the provider proof and redeems it for the allocation's enrollment credential.
func redeemWorkerChallenge(ctx context.Context, client *http.Client, base, allocation string, prover workerProver,
	private ed25519.PrivateKey, encoded string, q appdir.WorkerChallenge,
) (appdir.WorkerCredential, error) {
	if q.Allocation != allocation || q.PublicKey != encoded || !strings.HasPrefix(q.Nonce, "wn_") || q.ProviderRef == "" ||
		!time.Now().Before(q.ExpiresAt) {
		return appdir.WorkerCredential{}, errors.New("challenge does not bind this allocation and worker key")
	}
	proof, err := prover.Prove(ctx, q)
	if err != nil {
		return appdir.WorkerCredential{}, err
	}
	body, err := json.Marshal(map[string]string{
		"nonce": q.Nonce, "signature": base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, q.Binding())), "provider_proof": proof,
	})
	if err != nil {
		return appdir.WorkerCredential{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/worker-enrollment/"+url.PathEscape(allocation)+"/redeem", bytes.NewReader(body))
	if err != nil {
		return appdir.WorkerCredential{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return appdir.WorkerCredential{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var env struct {
		OK   bool                    `json:"ok"`
		Data appdir.WorkerCredential `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env); err != nil || !env.OK ||
		!strings.HasPrefix(env.Data.Token, "aw_") {
		return appdir.WorkerCredential{}, fmt.Errorf("redeem refused: %s", resp.Status)
	}
	return env.Data, nil
}

// enrollWorkerSelf enrolls without an operator (ADR-091). It claims a challenge with a proof
// that binds the allocation, the provider resource it runs as and its new key, retrying with
// backoff while the claim is refused: at boot the allocation's provider reference may not be
// recorded yet. It then redeems the challenge as a relayed worker does. The private key and
// credential never leave this process.
func enrollWorkerSelf(ctx context.Context, client *http.Client, base, allocation string, prover workerProver,
	retry time.Duration,
) (appdir.WorkerCredential, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return appdir.WorkerCredential{}, err
	}
	defer clear(private)
	encoded := base64.RawURLEncoding.EncodeToString(public)
	ref, err := prover.Ref(ctx)
	if err != nil {
		return appdir.WorkerCredential{}, fmt.Errorf("provider identity: %w", err)
	}
	wait := retry
	for {
		q, err := claimWorkerChallenge(ctx, client, base, allocation, prover, ref, encoded)
		if err == nil {
			slog.Info("worker boot stage", "stage", "claim", "status", "ok")
			return redeemWorkerChallenge(ctx, client, base, allocation, prover, private, encoded, q)
		}
		slog.Info("worker claim refused; retrying", "allocation", allocation, "error", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return appdir.WorkerCredential{}, fmt.Errorf("claim: %w", err)
		case <-time.After(wait):
		}
		wait = min(2*wait, 15*time.Second)
	}
}

// claimWorkerChallenge asks the API for this worker's challenge, proving the provider resource.
func claimWorkerChallenge(ctx context.Context, client *http.Client, base, allocation string, prover workerProver,
	ref, encoded string,
) (appdir.WorkerChallenge, error) {
	target := appdir.WorkerChallenge{
		Allocation: allocation, ProviderRef: ref, PublicKey: encoded, ExpiresAt: time.Now().Add(time.Minute),
	}
	proof, err := prover.Prove(ctx, target)
	if err != nil {
		return appdir.WorkerChallenge{}, err
	}
	body, err := json.Marshal(map[string]string{"public_key": encoded, "provider_ref": ref, "provider_proof": proof})
	if err != nil {
		return appdir.WorkerChallenge{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		base+"/v1/worker-enrollment/"+url.PathEscape(allocation)+"/claim", bytes.NewReader(body))
	if err != nil {
		return appdir.WorkerChallenge{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return appdir.WorkerChallenge{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var env struct {
		OK   bool                   `json:"ok"`
		Data appdir.WorkerChallenge `json:"data"`
	}
	if resp.StatusCode != http.StatusCreated ||
		json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env) != nil || !env.OK {
		return appdir.WorkerChallenge{}, fmt.Errorf("claim refused: %s", resp.Status)
	}
	return env.Data, nil
}

// readRelayedChallenge reads one bounded JSON line, giving up when ctx ends.
func readRelayedChallenge(ctx context.Context, in io.Reader) (appdir.WorkerChallenge, error) {
	type result struct {
		line []byte
		err  error
	}
	read := make(chan result, 1)
	go func() {
		line, err := bufio.NewReaderSize(io.LimitReader(in, 16<<10), 16<<10).ReadBytes('\n')
		read <- result{line, err}
	}()
	var q appdir.WorkerChallenge
	select {
	case <-ctx.Done():
		return q, errors.New("timed out waiting for the relayed challenge")
	case r := <-read:
		// A final line without a newline is accepted; any other read error is not.
		if r.err != nil && (!errors.Is(r.err, io.EOF) || len(r.line) == 0) {
			return q, errors.New("relay closed before sending a challenge")
		}
		if err := json.Unmarshal(r.line, &q); err != nil {
			return q, errors.New("relayed challenge is not valid JSON")
		}
		return q, nil
	}
}
