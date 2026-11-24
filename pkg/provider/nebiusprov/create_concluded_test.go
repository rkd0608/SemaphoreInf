package nebiusprov

import (
	"context"
	"errors"
	"testing"
	"time"

	operations "github.com/nebius/gosdk/operations"
	commonpb "github.com/nebius/gosdk/proto/nebius/common/v1"
	computesdk "github.com/nebius/gosdk/services/nebius/compute/v1"
	grpc "google.golang.org/grpc"
)

// fakeOperation implements only what CreateConcluded consults; embedding the interface keeps
// the rest unreachable for this code path.
type fakeOperation struct {
	operations.Operation
	finishedAt *time.Time
	successful bool
}

func (f fakeOperation) FinishedAt() *time.Time { return f.finishedAt }
func (f fakeOperation) Successful() bool       { return f.successful }

func (f fakeOperation) toOp() operations.Operation { return f }

// stubInstances satisfies the launcher's instance-service dependency with only GetOperation.
type stubInstances struct {
	computesdk.InstanceService
	op  operations.Operation
	err error
}

func (s *stubInstances) GetOperation(context.Context, *commonpb.GetOperationRequest, ...grpc.CallOption) (operations.Operation, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.op, nil
}

func finished(successful bool) operations.Operation {
	t := time.Now()
	return fakeOperation{finishedAt: &t, successful: successful}.toOp()
}

// TestCreateConcludedMapsOperationState pins the launcher's operation judgment: a pending
// operation is not concluded (so absence waits), a successful one created the resource, and
// a failed one created nothing. Conclusion anchors on FinishedAt, not on the status object,
// because live records show successful operations with an empty status.
func TestCreateConcludedMapsOperationState(t *testing.T) {
	l := &Launcher{instances: &stubInstances{op: fakeOperation{}.toOp()}} // nothing finished
	concluded, created, err := l.CreateConcluded(context.Background(), "computeoperation-x")
	if err != nil {
		t.Fatalf("pending: %v", err)
	}
	if concluded || created {
		t.Fatalf("pending operation reported concluded=%v created=%v", concluded, created)
	}

	l.instances.(*stubInstances).op = finished(true)
	concluded, created, err = l.CreateConcluded(context.Background(), "computeoperation-x")
	if err != nil || !concluded || !created {
		t.Fatalf("successful operation: concluded=%v created=%v err=%v", concluded, created, err)
	}

	l.instances.(*stubInstances).op = finished(false)
	concluded, created, err = l.CreateConcluded(context.Background(), "computeoperation-x")
	if err != nil || !concluded || created {
		t.Fatalf("failed operation: concluded=%v created=%v err=%v", concluded, created, err)
	}

	if _, _, err := l.CreateConcluded(context.Background(), "Not valid!"); err == nil {
		t.Fatal("an invalid operation reference was accepted")
	}
}

// TestCreateConcludedRequiresReachableService pins that an unreachable operation service is
// an error, which the reconciler turns into an uncertain row instead of a false absence.
func TestCreateConcludedRequiresReachableService(t *testing.T) {
	l := &Launcher{instances: &stubInstances{err: errors.New("connection refused")}}
	if _, _, err := l.CreateConcluded(context.Background(), "computeoperation-x"); err == nil {
		t.Fatal("an unreachable operation service must error, not conclude")
	}
}
