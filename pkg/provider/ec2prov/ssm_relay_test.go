package ec2prov

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// ssmInstance simulates Run Command for one instance. Reads return the worker line; writes are
// executed by a real shell against a real FIFO in a temporary directory.
type ssmInstance struct {
	t        *testing.T
	mu       sync.Mutex
	dir      string
	line     string
	commands map[string]string
	pending  map[string]int
	status   string
}

var writeCommand = regexp.MustCompile(`^printf '%s' '[A-Za-z0-9+/=]+' \| base64 -d > /run/semaphore/relay/to-worker$`)

func (s *ssmInstance) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != "https://ssm.us-east-1.amazonaws.com/" || !strings.Contains(r.Header.Get("Authorization"), "/us-east-1/ssm/aws4_request") {
		return nil, errors.New("unapproved or unsigned SSM request")
	}
	raw, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	reply := func(code int, v any) (*http.Response, error) {
		body, _ := json.Marshal(v)
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	}
	switch r.Header.Get("X-Amz-Target") {
	case "AmazonSSM.SendCommand":
		var in struct {
			DocumentName string
			InstanceIds  []string
			Parameters   map[string][]string
		}
		if json.Unmarshal(raw, &in) != nil || in.DocumentName != "AWS-RunShellScript" || len(in.InstanceIds) != 1 ||
			in.InstanceIds[0] != "i-0123456789abcdef0" || len(in.Parameters["commands"]) != 1 {
			return reply(400, map[string]string{"__type": "InvalidParameters"})
		}
		id := "0123abcd-0123-0123-0123-0123456789a" + string(rune('0'+len(s.commands)))
		s.commands[id], s.pending[id] = in.Parameters["commands"][0], 1
		return reply(200, map[string]any{"Command": map[string]string{"CommandId": id}})
	case "AmazonSSM.GetCommandInvocation":
		var in struct{ CommandId, InstanceId string }
		_ = json.Unmarshal(raw, &in)
		command, ok := s.commands[in.CommandId]
		if !ok {
			return reply(400, map[string]string{"__type": "com.amazonaws#InvocationDoesNotExist"})
		}
		if s.pending[in.CommandId] > 0 {
			s.pending[in.CommandId]--
			return reply(200, map[string]string{"Status": "InProgress"})
		}
		if s.status != "" {
			return reply(200, map[string]string{"Status": s.status})
		}
		switch {
		case command == "timeout 60 head -n 1 /run/semaphore/relay/from-worker":
			return reply(200, map[string]string{"Status": "Success", "StandardOutputContent": s.line + "\n"})
		case writeCommand.MatchString(command):
			local := strings.ReplaceAll(command, "/run/semaphore/relay", s.dir)
			if out, err := exec.Command("sh", "-c", local).CombinedOutput(); err != nil {
				s.t.Errorf("write command failed in a real shell: %v %s", err, out)
			}
			return reply(200, map[string]string{"Status": "Success"})
		}
		s.t.Errorf("unexpected relay command %q", command)
		return reply(200, map[string]string{"Status": "Failed"})
	}
	return reply(400, map[string]string{"__type": "UnknownOperation"})
}

func TestSSMRelayCarriesOneLineEachWayWithoutShellInjection(t *testing.T) {
	dir := t.TempDir()
	if err := exec.Command("mkfifo", filepath.Join(dir, "to-worker")).Run(); err != nil {
		t.Skip("mkfifo unavailable")
	}
	instance := &ssmInstance{t: t, dir: dir, line: `{"allocation_id":"a","public_key":"k"}`, commands: map[string]string{}, pending: map[string]int{}}
	relay, err := NewSSMRelay("us-east-1", aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "AKIDRELAY", SecretAccessKey: "relay-secret"}, nil
	}), instance)
	if err != nil {
		t.Fatal(err)
	}
	relay.poll = 10 * time.Millisecond
	line, err := relay.ReadWorkerLine(t.Context(), "i-0123456789abcdef0")
	if err != nil || line != instance.line {
		t.Fatalf("read: %q %v", line, err)
	}
	// A hostile challenge must arrive byte for byte and never run.
	hostile := `{"nonce":"wn_x'; touch /tmp/pwned; echo '$(id)` + "`id`" + `"}`
	got := make(chan string, 1)
	go func() {
		f, err := os.Open(filepath.Join(dir, "to-worker"))
		if err != nil {
			got <- ""
			return
		}
		defer func() { _ = f.Close() }()
		data, _ := io.ReadAll(f)
		got <- string(data)
	}()
	if err := relay.WriteChallenge(t.Context(), "i-0123456789abcdef0", []byte(hostile)); err != nil {
		t.Fatal(err)
	}
	if delivered := <-got; delivered != hostile+"\n" {
		t.Fatalf("challenge changed in transit: %q", delivered)
	}
	if _, err := os.Stat("/tmp/pwned"); err == nil {
		t.Fatal("challenge content executed on the instance")
	}
	if err := relay.WriteChallenge(t.Context(), "i-0123456789abcdef0", []byte("two\nlines")); err == nil {
		t.Fatal("a multi-line challenge was relayed")
	}
	if _, err := relay.ReadWorkerLine(t.Context(), "i-bad; rm -rf /"); err == nil {
		t.Fatal("an invalid instance reached SSM")
	}
	instance.status = "TimedOut"
	if _, err := relay.ReadWorkerLine(t.Context(), "i-0123456789abcdef0"); err == nil || !strings.Contains(err.Error(), "TimedOut") {
		t.Fatalf("a timed-out read was not reported: %v", err)
	}
	instance.status, instance.line = "", ""
	if _, err := relay.ReadWorkerLine(t.Context(), "i-0123456789abcdef0"); err == nil {
		t.Fatal("an empty worker line was accepted")
	}
}
