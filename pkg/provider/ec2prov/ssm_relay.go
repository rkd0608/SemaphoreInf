package ec2prov

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// SSMRelay carries the enrollment relay between a worker's FIFOs and the operator through AWS
// Systems Manager Run Command. Both payloads are non-secret by design: the worker's public key
// line and the challenge are useless without the instance identity and the worker's private
// key. Command parameters and output may therefore be retained by SSM.
// [Run Command](https://docs.aws.amazon.com/systems-manager/latest/userguide/run-command.html)
type SSMRelay struct {
	region      string
	credentials aws.CredentialsProvider
	http        *http.Client
	poll        time.Duration
}

var ssmCommandID = regexp.MustCompile(`^[a-f0-9-]{36}$`)

func NewSSMRelay(region string, credentials aws.CredentialsProvider, transport http.RoundTripper) (*SSMRelay, error) {
	if !regionName.MatchString(region) || credentials == nil {
		return nil, errors.New("SSM relay requires a region and process-only operator credentials")
	}
	return &SSMRelay{region: region, credentials: credentials, poll: 2 * time.Second, http: &http.Client{
		Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

const (
	relayFromWorker = "/run/semaphore/relay/from-worker"
	relayToWorker   = "/run/semaphore/relay/to-worker"
)

// ReadWorkerLine reads the worker's one relay line from its FIFO on the instance.
func (s *SSMRelay) ReadWorkerLine(ctx context.Context, instance string) (string, error) {
	out, err := s.run(ctx, instance, "timeout 60 head -n 1 "+relayFromWorker)
	if err != nil {
		return "", err
	}
	line := strings.TrimRight(out, "\n")
	if line == "" || strings.Contains(line, "\n") || len(line) > 16<<10 {
		return "", errors.New("SSM relay did not return exactly one worker line")
	}
	return line, nil
}

// WriteChallenge writes one challenge line into the worker's FIFO. It travels base64-encoded,
// so its content can never become shell syntax on the instance.
func (s *SSMRelay) WriteChallenge(ctx context.Context, instance string, line []byte) error {
	line = bytes.TrimRight(line, "\n")
	if len(line) == 0 || len(line) > 16<<10 || bytes.ContainsAny(line, "\n\r") {
		return errors.New("challenge must be one line")
	}
	encoded := base64.StdEncoding.EncodeToString(append(line, '\n'))
	_, err := s.run(ctx, instance, "printf '%s' '"+encoded+"' | base64 -d > "+relayToWorker)
	return err
}

// run sends one AWS-RunShellScript command to exactly one instance and waits for its result.
func (s *SSMRelay) run(ctx context.Context, instance, command string) (string, error) {
	if !instanceID.MatchString(instance) {
		return "", errors.New("invalid instance")
	}
	var sent struct {
		Command struct {
			CommandID string `json:"CommandId"`
		} `json:"Command"`
	}
	if err := s.call(ctx, "SendCommand", map[string]any{
		"DocumentName": "AWS-RunShellScript", "InstanceIds": []string{instance}, "TimeoutSeconds": 120,
		"Comment":    "semaphore worker enrollment relay",
		"Parameters": map[string][]string{"commands": {command}, "executionTimeout": {"90"}},
	}, &sent); err != nil {
		return "", err
	}
	if !ssmCommandID.MatchString(sent.Command.CommandID) {
		return "", errors.New("SSM returned an invalid command ID")
	}
	for {
		var inv struct {
			Status, StandardOutputContent string
		}
		err := s.call(ctx, "GetCommandInvocation", map[string]string{"CommandId": sent.Command.CommandID, "InstanceId": instance}, &inv)
		var apiErr *ssmError
		switch {
		case errors.As(err, &apiErr) && apiErr.Type == "InvocationDoesNotExist":
		case err != nil:
			return "", err
		case inv.Status == "Success":
			return inv.StandardOutputContent, nil
		case inv.Status == "Pending" || inv.Status == "InProgress" || inv.Status == "Delayed":
		default:
			return "", fmt.Errorf("SSM relay command ended with status %q", inv.Status)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(s.poll):
		}
	}
}

type ssmError struct {
	Type   string
	Status int
}

func (e *ssmError) Error() string { return fmt.Sprintf("SSM API %d %s", e.Status, e.Type) }

func (s *SSMRelay) call(ctx context.Context, target string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://ssm."+s.region+".amazonaws.com/", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "AmazonSSM."+target)
	credentials, err := s.credentials.Retrieve(ctx)
	if err != nil {
		return errors.New("SSM relay credentials unavailable")
	}
	if err := v4.NewSigner().SignHTTP(ctx, credentials, req, digest(body), "ssm", s.region, time.Now()); err != nil {
		return errors.New("could not sign SSM request")
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return errors.New("SSM request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return errors.New("SSM response unreadable")
	}
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Type string `json:"__type"`
		}
		_ = json.Unmarshal(raw, &failure)
		if i := strings.LastIndex(failure.Type, "#"); i >= 0 {
			failure.Type = failure.Type[i+1:]
		}
		return &ssmError{Type: failure.Type, Status: resp.StatusCode}
	}
	if json.Unmarshal(raw, out) != nil {
		return errors.New("invalid SSM response")
	}
	return nil
}
