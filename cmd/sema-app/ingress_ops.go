package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/provider/ec2prov"
)

// Operator tooling for the worker ingress CA, gateway credentials and the enrollment relay.
// Key files are created with O_EXCL in private directories and are never printed.

const (
	ingressCAFile      = "ca.pem"
	ingressCAKeyFile   = "ca-key.pem"
	gatewayCertFile    = "gateway.pem"
	gatewayCertKeyFile = "gateway-key.pem"
)

func runIngressCA(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sema-app ingress-ca init|gateway-cert")
	}
	switch args[0] {
	case "init":
		return ingressCAInit(args[1:], os.Stdout)
	case "gateway-cert":
		return ingressGatewayCert(args[1:], os.Stdout)
	}
	return fmt.Errorf("unknown ingress-ca action %q", args[0])
}

// privateDir creates dir with 0700, or accepts an existing directory nobody else can read.
func privateDir(dir string) error {
	if dir == "" {
		return errors.New("a directory is required")
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("directory must be a real directory with no group or other access")
	}
	return nil
}

// writeNew never replaces an existing file, so a CA or key is never silently rotated.
func writeNew(path string, data []byte, perm os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Sync(), file.Close())
}

func ingressCAInit(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app ingress-ca init", flag.ContinueOnError)
	dir := flags.String("dir", "", "new private directory for ca.pem and ca-key.pem")
	days := flags.Int("days", 365, "CA lifetime in days")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *days < 1 || *days > 3650 {
		return errors.New("ingress-ca init requires --dir and --days of 1-3650")
	}
	if err := privateDir(*dir); err != nil {
		return err
	}
	_, certPEM, keyPEM, err := ingress.GenerateAuthority(time.Duration(*days) * 24 * time.Hour)
	if err != nil {
		return err
	}
	defer clear(keyPEM)
	// Write the key first: a certificate without its key is useless, never the reverse.
	if err := writeNew(filepath.Join(*dir, ingressCAKeyFile), keyPEM, 0o600); err != nil {
		return err
	}
	if err := writeNew(filepath.Join(*dir, ingressCAFile), certPEM, 0o644); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]string{
		"ca_certificate": filepath.Join(*dir, ingressCAFile), "ca_key": filepath.Join(*dir, ingressCAKeyFile),
	})
}

func ingressGatewayCert(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app ingress-ca gateway-cert", flag.ContinueOnError)
	caDir := flags.String("ca-dir", "", "directory holding ca.pem and ca-key.pem")
	outDir := flags.String("out-dir", "", "new private directory for the gateway credential")
	days := flags.Int("days", 30, "gateway certificate lifetime in days (1-30)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *caDir == "" || *days < 1 || *days > 30 {
		return errors.New("ingress-ca gateway-cert requires --ca-dir, --out-dir and --days of 1-30")
	}
	certPEM, err := os.ReadFile(filepath.Join(*caDir, ingressCAFile))
	if err != nil {
		return err
	}
	caKey, err := os.ReadFile(filepath.Join(*caDir, ingressCAKeyFile))
	if err != nil {
		return err
	}
	authority, err := ingress.NewAuthority(certPEM, caKey)
	clear(caKey)
	if err != nil {
		return err
	}
	if err := privateDir(*outDir); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := authority.IssueGateway(&key.PublicKey, time.Duration(*days)*24*time.Hour)
	if err != nil {
		return err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	defer clear(keyPEM)
	clear(pkcs8)
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	files := []struct {
		name string
		data []byte
		perm os.FileMode
	}{
		{gatewayCertKeyFile, keyPEM, 0o600},
		{gatewayCertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644},
		{ingressCAFile, certPEM, 0o644},
	}
	for _, f := range files {
		if err := writeNew(filepath.Join(*outDir, f.name), f.data, f.perm); err != nil {
			return err
		}
	}
	return json.NewEncoder(out).Encode(map[string]string{
		"SEMA_GATEWAY_INGRESS_CA":   filepath.Join(*outDir, ingressCAFile),
		"SEMA_GATEWAY_INGRESS_CERT": filepath.Join(*outDir, gatewayCertFile),
		"SEMA_GATEWAY_INGRESS_KEY":  filepath.Join(*outDir, gatewayCertKeyFile),
		"expires_at":                leaf.NotAfter.UTC().Format(time.RFC3339),
	})
}

// runWorkerRelay is the trusted operator half of worker enrollment. It reads the worker's one
// relay line on stdin, creates the challenge with the operator credential
// (SEMA_APP_ADMIN_TOKEN), checks that the reply binds the same allocation and key, and writes
// the challenge as one line on stdout. Connect it to the worker's stdout and stdin.
func runWorkerRelay(args []string) error {
	flags := flag.NewFlagSet("sema-app worker-relay", flag.ContinueOnError)
	allocation := flags.String("allocation", "", "allocation ID the worker must name")
	instance := flags.String("ssm-instance", "", "relay through AWS Systems Manager to this EC2 instance instead of stdin/stdout")
	if err := flags.Parse(args); err != nil {
		return err
	}
	base := strings.TrimRight(os.Getenv("SEMA_API_URL"), "/")
	token := os.Getenv("SEMA_APP_ADMIN_TOKEN")
	if flags.NArg() != 0 || *allocation == "" || base == "" || len(token) < 32 {
		return errors.New("worker-relay requires --allocation, SEMA_API_URL and SEMA_APP_ADMIN_TOKEN")
	}
	client, err := preparedWorkerHTTPClient(base)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if *instance == "" {
		return relayWorkerChallenge(ctx, client, base, token, *allocation, os.Stdin, os.Stdout)
	}
	relay, err := ssmRelayFromEnvironment()
	if err != nil {
		return err
	}
	return relayOverSSM(ctx, relay, client, base, token, *allocation, *instance)
}

// workerLineRelay is the hosted relay channel to one instance's enrollment FIFOs.
type workerLineRelay interface {
	ReadWorkerLine(context.Context, string) (string, error)
	WriteChallenge(context.Context, string, []byte) error
}

// ssmRelayFromEnvironment uses process-only operator credentials for Systems Manager.
func ssmRelayFromEnvironment() (*ec2prov.SSMRelay, error) {
	region := os.Getenv("SEMA_SSM_REGION")
	if region == "" {
		region = os.Getenv("SEMA_WORKER_EC2_REGION")
	}
	credentials, _, err := awsCredentials("SEMA_SSM")
	if err != nil {
		return nil, err
	}
	return ec2prov.NewSSMRelay(region, credentials, nil)
}

// relayOverSSM reads the worker's key line from the instance, creates the challenge with the
// same checks as the stdio relay, and delivers it only if it names that exact instance.
func relayOverSSM(ctx context.Context, relay workerLineRelay, client *http.Client, base, token, allocation, instance string) error {
	line, err := relay.ReadWorkerLine(ctx, instance)
	if err != nil {
		return fmt.Errorf("read worker relay line: %w", err)
	}
	var challenge bytes.Buffer
	if err := relayWorkerChallenge(ctx, client, base, token, allocation, strings.NewReader(line+"\n"), &challenge); err != nil {
		return err
	}
	var q appdir.WorkerChallenge
	if err := json.Unmarshal(challenge.Bytes(), &q); err != nil || q.ProviderRef != instance {
		return errors.New("the challenge names another provider resource than the relayed instance")
	}
	return relay.WriteChallenge(ctx, instance, challenge.Bytes())
}

func relayWorkerChallenge(ctx context.Context, client *http.Client, base, token, allocation string, in io.Reader, out io.Writer) error {
	line, err := bufio.NewReaderSize(io.LimitReader(in, 16<<10), 16<<10).ReadBytes('\n')
	// A final line without a newline is accepted; any other read error is not.
	if err != nil && (!errors.Is(err, io.EOF) || len(line) == 0) {
		return errors.New("worker closed the relay before sending its key")
	}
	var request workerRelayRequest
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || request.Allocation != allocation {
		return errors.New("relay request does not name this allocation")
	}
	if raw, err := base64.RawURLEncoding.Strict().DecodeString(request.PublicKey); err != nil || len(raw) != ed25519.PublicKeySize {
		return errors.New("relay request does not carry an Ed25519 worker key")
	}
	body, err := json.Marshal(map[string]string{"public_key": request.PublicKey})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		base+"/v1/worker-enrollment/"+url.PathEscape(allocation)+"/challenge", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	var env struct {
		OK    bool                   `json:"ok"`
		Data  appdir.WorkerChallenge `json:"data"`
		Error string                 `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env); err != nil || !env.OK {
		return fmt.Errorf("challenge refused: %s", resp.Status)
	}
	if env.Data.Allocation != allocation || env.Data.PublicKey != request.PublicKey || !strings.HasPrefix(env.Data.Nonce, "wn_") {
		return errors.New("control plane returned a challenge for another allocation or key")
	}
	return json.NewEncoder(out).Encode(env.Data)
}
