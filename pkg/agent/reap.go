package agent

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ReapLabelled force-removes every container carrying label=value and confirms none remain.
// A restarting agent calls it before allocating, so a crashed incarnation leaves no orphans.
func ReapLabelled(ctx context.Context, docker, label, value string) (int, error) {
	if docker == "" {
		docker = "docker"
	}
	if label == "" || value == "" || strings.ContainsAny(label+value, "=\r\n\x00") {
		return 0, errors.New("reap: invalid ownership label")
	}
	list := func() ([]string, error) {
		out, err := runDocker(ctx, docker, "ps", "--all", "--no-trunc", "--filter", "label="+label+"="+value, "--format", "{{.ID}}")
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, id := range strings.Fields(out) {
			if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" {
				return nil, errors.New("reap: ambiguous container listing")
			}
			ids = append(ids, id)
		}
		return ids, nil
	}
	ids, err := list()
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if _, err := runDocker(ctx, docker, "rm", "--force", id); err != nil {
			return 0, fmt.Errorf("reap %s: %w", id[:12], err)
		}
	}
	left, err := list()
	if err != nil {
		return 0, err
	}
	if len(left) != 0 {
		return 0, fmt.Errorf("reap: %d labelled containers remain", len(left))
	}
	return len(ids), nil
}

func runDocker(ctx context.Context, docker string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, docker, args...)
	cmd.Env = dockerCommandEnvironment()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("container runtime operation failed: %w", err)
	}
	return string(out), nil
}
