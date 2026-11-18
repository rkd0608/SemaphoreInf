package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// ContainerReceipt is an assertion supplied by the trusted OUTER launcher after
// it creates the pinned image. It is not self-attestation or a customer app field.
// The outer launcher retains container ownership and confirms its termination.
type ContainerReceipt struct {
	RunID       string `json:"run_id"`
	ContainerID string `json:"container_id"`
	Image       string `json:"image"`
	SpecSHA256  string `json:"spec_sha256"`
}

// LoadContainerReceipt reads the outer launcher's receipt from a file, or from an environment
// variable when path is "env:NAME" (providers that cannot add a per-allocation file).
func LoadContainerReceipt(path string) (ContainerReceipt, error) {
	var receipt ContainerReceipt
	var data []byte
	if name, ok := strings.CutPrefix(path, "env:"); ok {
		data = []byte(os.Getenv(name))
		if len(data) == 0 {
			return receipt, errors.New("container receipt environment variable is empty")
		}
	} else {
		file, err := os.Open(path)
		if err != nil {
			return receipt, err
		}
		defer func() { _ = file.Close() }()
		if data, err = io.ReadAll(io.LimitReader(file, 4097)); err != nil {
			return receipt, err
		}
	}
	if len(data) > 4096 {
		return receipt, errors.New("container receipt too large")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&receipt); err != nil {
		return receipt, err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return receipt, errors.New("container receipt must contain one object")
	}
	return receipt, nil
}

// Validate checks receipt/spec binding without starting a process or sampling GPUs.
func (receipt ContainerReceipt) Validate(spec appspec.Spec) error {
	digest, err := spec.Digest()
	if err != nil {
		return err
	}
	if receipt.RunID == "" || receipt.ContainerID == "" || receipt.Image != spec.Image || receipt.SpecSHA256 != digest || strings.ContainsAny(receipt.RunID+receipt.ContainerID, "\x00\r\n") {
		return errors.New("container entry requires an outer-launcher receipt matching image and spec")
	}
	return nil
}

// NewContainedAppReplica supervises an app inside its already-owned pinned image.
// Process exit never stands in for outer-container termination.
func NewContainedAppReplica(spec appspec.Spec, receipt ContainerReceipt, gpus []string, sample GPUSampler) (*AppReplica, error) {
	if spec.Scaling.MaxReplicas != 1 {
		return nil, fmt.Errorf("container entry owns one app process; max_replicas must be 1")
	}
	return NewContainedFleetReplica(spec, receipt, gpus, sample)
}

// NewContainedFleetReplica is the fleet form: this container still owns exactly one app
// process, while the app's max_replicas bounds the whole fleet of such containers (ADR-060).
func NewContainedFleetReplica(spec appspec.Spec, receipt ContainerReceipt, gpus []string, sample GPUSampler) (*AppReplica, error) {
	if err := receipt.Validate(spec); err != nil {
		return nil, err
	}
	r, err := newAppReplica(spec, AppReplicaOptions{HostPort: spec.Port, GPUs: gpus, Sample: sample, BaselineWaitS: 60}, true)
	if err != nil {
		return nil, err
	}
	r.supervisor.Output = os.Stderr
	r.supervisor.Environment = func() []string {
		var result []string
		for _, entry := range os.Environ() {
			// Platform credentials (DSN, admin/session tokens, operator key) never reach the model.
			key, _, _ := strings.Cut(entry, "=")
			if !strings.HasPrefix(key, "SEMA_") {
				result = append(result, entry)
			}
		}
		return result
	}
	return r, nil
}
