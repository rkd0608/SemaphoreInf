package ec2prov

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/semaphoreinf/platform/pkg/buildworker"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// BuildGuest uses an operator signer (normally an SSH agent). The AMI contains
// only its public key. No grant, cloud credential, or private key enters EC2
// user-data, instance metadata, console output, disk, or the guest command line.
type BuildGuest struct {
	Executor *BuildExecutor
	Signer   ssh.Signer
}

func (g BuildGuest) Run(ctx context.Context, job appdir.BuildJob, attempt appdir.BuildExecution, grant buildworker.Transfer, logs io.Writer) error {
	if g.Executor == nil || g.Signer == nil || attempt.JobID != job.ID || attempt.Fence != job.Fence || !instanceID.MatchString(attempt.Handle) {
		return appdir.ErrInvalid
	}
	bootstrap, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var conn net.Conn
	var config *ssh.ClientConfig
	for bootstrap.Err() == nil {
		address, key, err := g.Executor.guestEndpoint(bootstrap, attempt)
		if err == nil {
			config = &ssh.ClientConfig{User: "semabuild", Auth: []ssh.AuthMethod{ssh.PublicKeys(g.Signer)}, HostKeyCallback: ssh.FixedHostKey(key)}
			conn, err = (&net.Dialer{Timeout: 5 * time.Second}).DialContext(bootstrap, "tcp", net.JoinHostPort(address, "22"))
			if err == nil {
				break
			}
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-bootstrap.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	if conn == nil {
		return errors.New("private build guest bootstrap unavailable")
	}
	defer conn.Close()
	// Bound both handshake and every subsequent channel operation. Context
	// cancellation closes the connection, without retrying an ambiguous Start.
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	transport, channels, requests, err := ssh.NewClientConn(conn, attempt.Handle, config)
	if err != nil {
		return errors.New("private build guest authentication failed")
	}
	_ = conn.SetDeadline(grant.ExpiresAt)
	client := ssh.NewClient(transport, channels, requests)
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return errors.New("private build guest session unavailable")
	}
	defer session.Close()
	input, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	defer clear(input)
	session.Stdin = bytes.NewReader(input)
	session.Stderr = logs
	// Guest stdout is an untrusted receipt, never a supervisor log or authority.
	session.Stdout = io.Discard
	if err := session.Run("/opt/sema-build/run-attempt"); err != nil {
		return errors.New("build guest command failed or its acknowledgement was lost")
	}
	return nil
}

// Bind the SSH endpoint and fresh host key to the exact already-verified VM.
// Empty or ambiguous console/inventory is pending, never trust-on-first-use.
func (b *BuildExecutor) guestEndpoint(ctx context.Context, attempt appdir.BuildExecution) (string, ssh.PublicKey, error) {
	observation, err := b.Inspect(ctx, attempt.AttemptID)
	if err != nil || observation.State != "running" || observation.Handle != attempt.Handle {
		return "", nil, appdir.ErrBuildExecutionUnknown
	}
	var inventory struct {
		Reservations []struct {
			Owner     string `xml:"ownerId"`
			Instances []struct {
				ID         string `xml:"instanceId"`
				IP         string `xml:"privateIpAddress"`
				PublicIP   string `xml:"ipAddress"`
				Profile    string `xml:"iamInstanceProfile>arn"`
				Metadata   string `xml:"metadataOptions>httpEndpoint"`
				Interfaces []struct {
					PublicIP string `xml:"association>publicIp"`
				} `xml:"networkInterfaceSet>item"`
			} `xml:"instancesSet>item"`
		} `xml:"reservationSet>item"`
	}
	if err := b.ec2.call(ctx, url.Values{"Action": {"DescribeInstances"}, "Version": {ec2APIVersion}, "InstanceId.1": {attempt.Handle}}, &inventory); err != nil {
		return "", nil, err
	}
	if len(inventory.Reservations) != 1 || inventory.Reservations[0].Owner != b.profile.Account || len(inventory.Reservations[0].Instances) != 1 {
		return "", nil, appdir.ErrBuildExecutionUnknown
	}
	vm := inventory.Reservations[0].Instances[0]
	address, err := netip.ParseAddr(vm.IP)
	if err != nil || !address.Is4() || !address.IsPrivate() || vm.PublicIP != "" || vm.ID != attempt.Handle || vm.Profile != "" || vm.Metadata != "disabled" {
		return "", nil, appdir.ErrBuildExecutionUnknown
	}
	for _, network := range vm.Interfaces {
		if network.PublicIP != "" {
			return "", nil, appdir.ErrBuildExecutionUnknown
		}
	}
	var console struct {
		InstanceID string `xml:"instanceId"`
		Output     string `xml:"output"`
	}
	if err := b.ec2.call(ctx, url.Values{"Action": {"GetConsoleOutput"}, "Version": {ec2APIVersion}, "InstanceId": {attempt.Handle}, "Latest": {"true"}}, &console); err != nil {
		return "", nil, err
	}
	if console.InstanceID != attempt.Handle {
		return "", nil, appdir.ErrBuildExecutionUnknown
	}
	raw, err := base64.StdEncoding.DecodeString(console.Output)
	if err != nil {
		return "", nil, appdir.ErrBuildExecutionUnknown
	}
	var key ssh.PublicKey
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "SEMA_BUILD_HOST_KEY=") {
			continue
		}
		if key != nil {
			return "", nil, appdir.ErrBuildExecutionUnknown
		}
		parsed, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(strings.TrimPrefix(line, "SEMA_BUILD_HOST_KEY="))))
		if err != nil || len(rest) != 0 || parsed.Type() != ssh.KeyAlgoED25519 {
			return "", nil, appdir.ErrBuildExecutionUnknown
		}
		key = parsed
	}
	if key == nil {
		return "", nil, appdir.ErrBuildExecutionUnknown
	}
	return address.String(), key, nil
}
