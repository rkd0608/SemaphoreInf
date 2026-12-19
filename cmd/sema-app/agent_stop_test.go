package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// blockingJoinDirectory never admits the agent: each join waits for the stop, then fails the
// way an HTTP join cut short by cancellation does.
type blockingJoinDirectory struct {
	appdir.AgentDirectory
	joining chan struct{}
}

func (d blockingJoinDirectory) Join(ctx context.Context, _, _, _ string, _ time.Duration) (appdir.Member, error) {
	select {
	case d.joining <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return appdir.Member{}, errors.New(`Post "http://127.0.0.1/join": context canceled`)
}

// A stop that lands during a join has started nothing and leaves nothing behind, so the
// agent loop must report a clean stop rather than the cancelled join.
func TestAgentStopDuringJoinIsACleanStop(t *testing.T) {
	dir := blockingJoinDirectory{joining: make(chan struct{}, 1)}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runAgent(ctx, dir, nil, "stop-during-join", "127.0.0.1", agentPorts{base: 18080}, false, []slotPlan{{}}, time.Second, nil, nil, agent.ContainerLimits{}, nil, nil, nil, "")
	}()
	select {
	case <-dir.joining:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent never joined")
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a stop during join was reported as a failure: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the agent did not stop")
	}
}
