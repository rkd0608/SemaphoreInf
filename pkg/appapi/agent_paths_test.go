package appapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

type refusingAgentStore struct{ AgentStore }

func (refusingAgentStore) AgentForToken(context.Context, string) (string, error) {
	return "", errors.New("no agent")
}

// Every operation a prepared worker may call must also be routed: an unrouted one answers 404
// before the prepared-worker dispatch is reached (found 2026-11-20 with image_identity).
func TestEveryPreparedWorkerOperationIsRouted(t *testing.T) {
	source, err := os.ReadFile("worker_readiness.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(source)
	start := strings.Index(body, "func (s *Server) preparedAgentCall(")
	end := strings.Index(body[start:], "\n}\n")
	if start < 0 || end < 0 {
		t.Fatal("preparedAgentCall not found")
	}
	ops := regexp.MustCompile(`case "([a-z_]+)":`).FindAllStringSubmatch(body[start:start+end], -1)
	if len(ops) < 10 {
		t.Fatalf("found only %d prepared operations", len(ops))
	}
	s := &Server{agents: refusingAgentStore{}}
	mux := http.NewServeMux()
	s.agentRoutes(mux)
	for _, op := range ops {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/agent/"+op[1], strings.NewReader("{}")))
		if rec.Code == http.StatusNotFound {
			t.Errorf("prepared operation %q has no route", op[1])
		}
	}
}
