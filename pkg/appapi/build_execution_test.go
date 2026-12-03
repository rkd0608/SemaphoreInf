package appapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestBuildExecutionChild(t *testing.T) {
	if os.Getenv("SEMA_BUILD_EXECUTION_CHILD") != "1" {
		t.Skip("trusted supervisor subprocess fixture")
	}
	time.Sleep(time.Minute)
}

// lostReplyBuildExecutor runs only a trusted test child. It exercises process
// ownership and ambiguous replies; it provides no build or VM isolation proof.
type lostReplyBuildExecutor struct {
	mu                         sync.Mutex
	dsn                        string
	cmd                        *exec.Cmd
	attempt                    string
	starts, inspections, stops int
	exited                     bool
}

func (e *lostReplyBuildExecutor) Start(ctx context.Context, _ appdir.BuildJob, attempt string) (appdir.BuildExecutionObservation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	db, err := pgx.Connect(ctx, e.dsn)
	if err != nil {
		return appdir.BuildExecutionObservation{}, err
	}
	defer func() { _ = db.Close(context.Background()) }()
	var state string
	if err := db.QueryRow(ctx, "SELECT state FROM app_build_launches WHERE attempt_id=$1", attempt).Scan(&state); err != nil || state != "launching" {
		return appdir.BuildExecutionObservation{}, errors.New("launch intent was not committed before Start")
	}
	if e.cmd != nil {
		return appdir.BuildExecutionObservation{}, errors.New("duplicate process launch")
	}
	binary, err := os.Executable()
	if err != nil {
		return appdir.BuildExecutionObservation{}, err
	}
	e.cmd = exec.Command(binary, "-test.run=^TestBuildExecutionChild$")
	e.cmd.Env = []string{"SEMA_BUILD_EXECUTION_CHILD=1"}
	if err := e.cmd.Start(); err != nil {
		return appdir.BuildExecutionObservation{}, err
	}
	e.starts++
	e.attempt = attempt
	return appdir.BuildExecutionObservation{}, errors.New("fixture lost launch reply after process started")
}

func (e *lostReplyBuildExecutor) Inspect(_ context.Context, attempt string) (appdir.BuildExecutionObservation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if attempt != e.attempt || e.cmd == nil || e.exited {
		return appdir.BuildExecutionObservation{}, errors.New("unresolved fixture attempt")
	}
	e.inspections++
	return appdir.BuildExecutionObservation{AttemptID: attempt, State: "running", Handle: fmt.Sprint(e.cmd.Process.Pid)}, nil
}

func (e *lostReplyBuildExecutor) Stop(_ context.Context, attempt string) (appdir.BuildExecutionObservation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if attempt != e.attempt || e.cmd == nil {
		return appdir.BuildExecutionObservation{}, errors.New("unresolved fixture attempt")
	}
	e.stops++
	if e.stops == 1 {
		return appdir.BuildExecutionObservation{}, errors.New("fixture termination unconfirmed")
	}
	if !e.exited {
		_ = e.cmd.Process.Kill()
		_ = e.cmd.Wait()
		e.exited = true
	}
	return appdir.BuildExecutionObservation{AttemptID: attempt, State: "stopped", Handle: fmt.Sprint(e.cmd.Process.Pid)}, nil
}

func (e *lostReplyBuildExecutor) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cmd != nil && !e.exited {
		_ = e.cmd.Process.Kill()
		_ = e.cmd.Wait()
		e.exited = true
	}
}
