package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

func (r *AppReplica) verifySharedHelper(ctx context.Context, id string) error {
	out, err := r.docker(ctx, "inspect", "--type", "container", id)
	if err != nil {
		return err
	}
	snapshot, err := parseContainerSnapshot([]byte(out))
	if err != nil {
		return err
	}
	return verifySharedHelperSnapshot(snapshot, r.opts.Labels)
}

func verifySharedHelperSnapshot(snapshot containerSnapshot, labels map[string]string) error {
	c := snapshot.profile
	h := c.HostConfig
	if snapshot.Image != secretHelperConfig || h.Privileged || !h.ReadonlyRootfs || sharesHost(h.NetworkMode) || sharesHost(h.PidMode) || sharesHost(h.IpcMode) || sharesHost(h.UTSMode) || sharesHost(h.UsernsMode) || h.Memory != 64<<20 || h.MemorySwap != 64<<20 || h.NanoCpus != 125000000 || h.PidsLimit == nil || *h.PidsLimit != 64 || h.ShmSize != 1<<20 || h.LogConfig.Type != "none" || len(h.CapAdd) > 0 || len(h.Devices) > 0 {
		return errors.New("shared helper runtime differs from bounded profile")
	}
	dropAll, secure := false, false
	for _, v := range h.CapDrop {
		if strings.EqualFold(strings.TrimPrefix(v, "CAP_"), "ALL") {
			dropAll = true
		}
	}
	for _, v := range h.SecurityOpt {
		if v == "no-new-privileges" || v == "no-new-privileges=true" || v == "no-new-privileges:true" {
			secure = true
		}
		if strings.Contains(v, "unconfined") {
			return errors.New("shared helper has unconfined security policy")
		}
	}
	if !dropAll || !secure {
		return errors.New("shared helper privilege profile differs")
	}
	if err := verifyContainerGPUAssignment(c, nil); err != nil {
		return err
	}
	for k, v := range labels {
		if c.Config.Labels[k] != v {
			return errors.New("shared helper ownership differs")
		}
	}
	return nil
}

// Two helpers fit inside the outer assignment's reserved 256 MiB / 250m CPU
// management allowance; customer limits are computed after that subtraction.
func sharedHelperArgs() []string {
	return []string{"--memory", "64m", "--memory-swap", "64m", "--cpus", "0.125", "--pids-limit", "64", "--shm-size", "1m", "--env", "NVIDIA_VISIBLE_DEVICES=void"}
}

func verifySharedContainer(c containerInspection, limits ContainerLimits, strict, secrets bool, labels map[string]string) error {
	h := c.HostConfig
	if !strict && (len(h.StorageOpt) != 1 || h.StorageOpt["size"] != fmt.Sprintf("%dm", limits.DiskMB)) {
		return errors.New("shared host writable disk quota differs from assignment")
	}
	if strict {
		// Docker preserves the effective tmpfs options as a comma-separated string.
		opts := map[string]bool{}
		for _, v := range strings.Split(h.Tmpfs["/tmp"], ",") {
			opts[v] = true
		}
		if !opts[fmt.Sprintf("size=%dm", limits.ScratchMB)] || !opts["nosuid"] || !opts["nodev"] {
			return errors.New("shared host scratch bound differs from assignment")
		}
	}
	log := h.LogConfig
	if secrets {
		if log.Type != "none" {
			return errors.New("shared host secret-bearing container logs are not disabled")
		}
	} else if log.Type != "local" || log.Config["max-size"] != "1m" || log.Config["max-file"] != "2" {
		return errors.New("shared host logs are not bounded")
	}
	for k, v := range labels {
		if c.Config.Labels[k] != v {
			return errors.New("shared host container ownership differs from assignment")
		}
	}
	return nil
}
