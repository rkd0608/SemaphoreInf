package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/buildworker"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/ec2prov"
)

// This file is credential-free. Cloud credentials and SSH agent access come
// only from the service process, never from a customer request or config JSON.
type buildServiceConfig struct {
	Profile             ec2prov.BuildVMProfile `json:"profile"`
	AMIManifestSHA256   string                 `json:"ami_manifest_sha256"`
	SupervisorPublicKey string                 `json:"supervisor_public_key"`
	TransferOrigin      string                 `json:"transfer_origin"`
	TransferListen      string                 `json:"transfer_listen"`
	TLSCert             string                 `json:"tls_cert"`
	TLSKey              string                 `json:"tls_key"`
	PreparationRoot     string                 `json:"preparation_root,omitempty"`
	PreparationMaxBytes int64                  `json:"preparation_max_bytes,omitempty"`
}

func startBuildService(parent context.Context, server *appapi.Server, store *appdir.Store, path string) (func(), error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg buildServiceConfig
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if len(raw) > 64<<10 || decoder.Decode(&cfg) != nil {
		return nil, errors.New("invalid build service configuration")
	}
	digest, decodeErr := hex.DecodeString(strings.TrimPrefix(cfg.AMIManifestSHA256, "sha256:"))
	if decodeErr != nil || len(digest) != 32 || cfg.AMIManifestSHA256 != "sha256:"+hex.EncodeToString(digest) {
		return nil, errors.New("build service requires the reviewed AMI manifest SHA-256")
	}
	if err := buildworker.ValidateOrigin(cfg.TransferOrigin); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(cfg.TransferOrigin, "https://") {
		return nil, errors.New("build transfer service requires HTTPS")
	}
	host, _, err := net.SplitHostPort(cfg.TransferListen)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsPrivate() {
		return nil, errors.New("build transfers must bind a numeric private network interface")
	}
	public, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(cfg.SupervisorPublicKey))
	if err != nil || len(rest) != 0 {
		return nil, errors.New("build profile requires its AMI's supervisor public key")
	}
	agentConnection, err := net.DialTimeout("unix", os.Getenv("SSH_AUTH_SOCK"), 5*time.Second)
	if err != nil {
		return nil, errors.New("build service SSH agent unavailable")
	}
	fail := func(err error) (func(), error) { agentConnection.Close(); return nil, err }
	signers, err := agent.NewClient(agentConnection).Signers()
	if err != nil {
		return fail(errors.New("build service SSH signer unavailable"))
	}
	var signer ssh.Signer
	for _, candidate := range signers {
		if string(candidate.PublicKey().Marshal()) == string(public.Marshal()) {
			signer = candidate
			break
		}
	}
	if signer == nil {
		return fail(errors.New("SSH agent lacks the build profile's supervisor key"))
	}
	credentials, explicit, err := awsCredentials("SEMA_BUILD_EC2")
	if err != nil || !explicit {
		return fail(errors.New("build service requires separate process-only SEMA_BUILD_EC2 credentials"))
	}
	executor, err := ec2prov.NewBuildExecutor(cfg.Profile, store, credentials, nil)
	if err != nil {
		return fail(err)
	}
	if err := server.EnableLocalBuildExecutor(executor); err != nil {
		return fail(err)
	}
	if err := server.EnableLocalBuildTransfers(); err != nil {
		return fail(err)
	}
	if cfg.PreparationRoot != "" || cfg.PreparationMaxBytes != 0 {
		if err := server.EnableManagedBuildPreparations(cfg.PreparationRoot, cfg.PreparationMaxBytes); err != nil {
			return fail(err)
		}
	}
	certificate, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
	if err != nil {
		return fail(errors.New("build transfer TLS certificate unavailable"))
	}
	listener, err := net.Listen("tcp", cfg.TransferListen)
	if err != nil {
		return fail(errors.New("build transfer listener unavailable"))
	}
	server.ConfigureBuildServiceIdentity(fmt.Sprintf("sha256:%x", sha256.Sum256(raw)), cfg.AMIManifestSHA256, cfg.Profile.Namespace, cfg.Profile.Image, cfg.Profile.Region, cfg.Profile.Account)
	ctx, cancel := context.WithCancel(parent)
	service := &http.Server{Handler: server.BuildTransferHandler(), ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 16 << 10}
	var workers sync.WaitGroup
	workers.Add(3)
	go func() { defer workers.Done(); server.RunManagedBuildPreparations(ctx) }()
	go func() {
		defer workers.Done()
		_ = service.Serve(tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}))
		cancel()
	}()
	go func() {
		defer workers.Done()
		_ = server.RunBuildSupervisor(ctx, ec2prov.BuildGuest{Executor: executor, Signer: signer}, cfg.TransferOrigin)
	}()
	return func() { cancel(); _ = service.Close(); workers.Wait(); agentConnection.Close() }, nil
}
