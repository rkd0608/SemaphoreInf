package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"regexp"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type retainedHostQualificationCase struct {
	ID               string   `json:"id"`
	Exercise         string   `json:"exercise"`
	RequiredEvidence []string `json:"required_evidence"`
	Status           string   `json:"status"`
}
type retainedHostQualificationPacket struct {
	Status              string                          `json:"status"`
	ProviderObservation string                          `json:"provider_observation"`
	SourceReview        string                          `json:"source_review"`
	PaidAuthorization   string                          `json:"paid_authorization"`
	InputSHA256         map[string]string               `json:"input_sha256"`
	Spec                appdir.HostSpec                 `json:"host_spec"`
	Limits              appdir.HostLimits               `json:"limits"`
	ProviderRef         string                          `json:"provider_ref"`
	HostEpoch           int64                           `json:"host_epoch"`
	Cases               []retainedHostQualificationCase `json:"cases"`
}

func retainedHostQualificationCases() []retainedHostQualificationCase {
	return []retainedHostQualificationCase{
		{"identity", "Observe the existing VM before registration, then enroll its actual host agent", []string{"complete provider read receipt including all network pages", "actual boot image/attachment and private route", "exact host/config/agent/runtime pins and controller/host/agent epochs", "registration booting before enrollment, ready only after authenticated inventory"}, "pending"},
		{"gpu", "Serve two successive one-GPU allocations on the same retained host", []string{"NVML UUID/driver/runtime and CDI readback", "effective device permissions and GPU list from inside each allocation", "useful output for both allocations and distinct process/allocation identities", "no compute process on released UUIDs and memory within frozen idle-baseline tolerance before reuse", "resource and assignment ledger readback with stable host epoch"}, "pending"},
		{"isolation", "Run a GPU allocation with a same-org CPU sibling; test denied host/sibling access using synthetic canaries", []string{"effective CPU/memory/PID/read-only/tmpfs/userns and mount readback", "CPU sibling cannot open GPU devices or host Docker socket", "host launch/management and sibling secrets/payload canaries absent from workload views", "denied metadata, sibling and unapproved network probes plus allowed control/data path", "first allocation writable canary absent from second after release; verified helper/network/secret-volume cleanup", "sibling continues useful output when the other allocation stops"}, "pending"},
		{"cleanup-fault", "Hold a test-owned GPU process or cleanup residue, then end its allocation", []string{"cleanup reports unconfirmed, assignment/devices remain reserved and new placement refuses", "no sibling process or device reset/termination", "release only after exact residue removal and independent clean GPU/baseline readback"}, "pending"},
		{"controller-restart", "Restart the owning controller while the host and test allocation remain live", []string{"old controller epoch fenced for writes", "exact same host/profile/ref adopted only by the new controller", "no second VM/allocation or duplicate resource accounting", "surviving workload useful output and actual assignment/device ledger"}, "pending"},
		{"agent-restart", "Stop and restart the host supervisor with an active test allocation, then repeat after clean release", []string{"bounded management lease loss, old management/child authority rejected when expired/fenced", "actual process/container/device state reconciled before capacity is available", "no ready placement from stale persisted state or uncertain cleanup", "explicit interruption/recovery outcome and subsequent useful allocation, or fail-closed quarantine with held capacity", "state-file digest/ref/epoch preserved; no operator reset to hide failure"}, "pending"},
		{"host-reboot", "Reboot only the selected test VM after approval and reconcile actual runtime state", []string{"same provider ref and boot identity verified again", "stale controller/host/child tokens and assignments cannot regain authority", "no free/ready devices until process absence and baseline are observed", "clean subsequent allocation or explicit quarantine with all unresolved reservations held", "all demand/failures, interruptions and idle/startup resource time retained"}, "pending"},
	}
}
func prepareRetainedHostQualification(c reviewedHostPoolConfig, probe appspec.Spec, pins map[string]string) (retainedHostQualificationPacket, error) {
	var packet retainedHostQualificationPacket
	if err := c.validate(); err != nil {
		return packet, err
	}
	if len(c.RetainedHosts) != 1 {
		return packet, errors.New("first qualification requires exactly one reviewed pre-provisioned host")
	}
	for _, name := range []string{"pool_config", "agent_binary", "gpu_runtime_profile", "probe_spec"} {
		if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(pins[name]) {
			return packet, errors.New("qualification requires all four input content hashes")
		}
	}
	r := c.RetainedHosts[0]
	m := r.Profile.Machine
	// A probe uses one GPU set (Plan 38): 1 GPU up to the host's GPUs and one replica's maximum.
	if m.GPU.Count < 1 || probe.GPU.Count < 1 || probe.GPU.Count > min(m.GPU.Count, appspec.MaxGPUsPerReplica) || probe.GPU.Type != m.GPU.Type || !regexp.MustCompile(`^[^\s@]+@sha256:[a-f0-9]{64}$`).MatchString(probe.Image) {
		return packet, errors.New("qualification requires a pinned probe whose GPU set fits the selected host")
	}
	if pins["agent_binary"] != m.AgentSHA256 || pins["gpu_runtime_profile"] != m.GPUProfileSHA256 {
		return packet, errors.New("local binary/runtime content differs from reviewed host profile")
	}
	spec, err := r.spec(c.HostPoolConfig)
	if err != nil {
		return packet, err
	}
	packet = retainedHostQualificationPacket{Status: "prepared_not_executed", ProviderObservation: "pending_live_independent_read", SourceReview: "required_before_execution", PaidAuthorization: "not_granted", InputSHA256: pins, Spec: spec, Limits: r.Limits, ProviderRef: r.Worker.Ref, HostEpoch: r.Worker.HostEpoch, Cases: retainedHostQualificationCases()}
	return packet, nil
}

// Offline only: no SDK, DSN, SSH, subprocess or environment credential access.
func runRetainedHostQualification(args []string) error {
	f := flag.NewFlagSet("retained-host-qualification", flag.ContinueOnError)
	pool := f.String("pool-config", "", "reviewed hostpool configuration JSON")
	binary := f.String("binary", "", "exact baked agent binary")
	runtime := f.String("gpu-profile", "", "exact baked GPU runtime profile JSON")
	probe := f.String("probe-spec", "", "digest-pinned test app spec using 1 to 8 of the host's GPUs")
	output := f.String("output", "", "new qualification preparation JSON")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *pool == "" || *binary == "" || *runtime == "" || *probe == "" || *output == "" {
		return errors.New("pool-config, binary, gpu-profile, probe-spec and output are required")
	}
	file, err := os.Open(*pool)
	if err != nil {
		return err
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return err
	}
	if st.Size() > 1<<20 {
		return errors.New("pool configuration exceeds 1 MiB")
	}
	var c reviewedHostPoolConfig
	if err := decodeProviderConfig(file, &c); err != nil {
		return err
	}
	spec, err := appspec.Load(*probe)
	if err != nil {
		return err
	}
	pins := map[string]string{}
	for name, path := range map[string]string{"pool_config": *pool, "agent_binary": *binary, "gpu_runtime_profile": *runtime, "probe_spec": *probe} {
		digest, err := fileSHA256(path)
		if err != nil {
			return err
		}
		pins[name] = digest
	}
	packet, err := prepareRetainedHostQualification(c, spec, pins)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(packet, "", "  ")
	if err != nil {
		return err
	}
	out, err := os.OpenFile(*output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := out.Write(append(raw, '\n'))
	closeErr := out.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	_, err = fmt.Fprintln(os.Stdout, "Prepared qualification packet; no registration or execution performed.")
	return err
}
