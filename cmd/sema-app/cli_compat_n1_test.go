package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// N-1 CLI compatibility. Customers keep running the previous CLI release across API releases,
// so the API must keep answering it. The previous release (v0.1.3, built 2026-12-16 from
// 393390d) decodes `GET /v1/orgs/{org}/apps/{app}?view=runtime` into the types frozen below,
// with encoding/json: a field whose JSON kind changes (string to object, number to string, ...)
// fails every decode, and that deploy wait would retry "status read failed" forever. When a CLI
// release ships, replace these with its types; never edit them to match a server change.

type n1OrgApp struct {
	App              string `json:"app"`
	Version          int64  `json:"version"`
	SpecSHA256       string `json:"spec_sha256"`
	State            string `json:"state"`
	ActiveRevision   string `json:"active_revision_id"`
	DesiredRevision  string `json:"desired_revision_id"`
	AdmissionMode    string `json:"admission_mode"`
	TrafficPhase     string `json:"traffic_phase"`
	OpenSessions     int    `json:"open_sessions"`
	ReadyReplicas    int    `json:"ready_replicas"`
	StartingReplicas int    `json:"starting_replicas"`
	AvailableSlots   int    `json:"available_slots"`
	SessionPath      string `json:"session_path"`
	AppID            string `json:"app_id,omitempty"`
	Spec             *struct {
		Protocol           string `json:"protocol"`
		Recycle            string `json:"recycle"`
		SessionsPerReplica int    `json:"sessions_per_replica"`
		MinWarm            int    `json:"min_warm"`
		MaxReplicas        int    `json:"max_replicas"`
		GPU                struct {
			Type  string `json:"type"`
			Count int    `json:"count"`
		} `json:"gpu"`
	} `json:"spec_summary,omitempty"`
	SecretVersions []string `json:"secret_versions"`
	ResolvedImage  *struct {
		Reference     string `json:"reference"`
		ConfigDigest  string `json:"config_digest"`
		Platform      string `json:"platform"`
		PullReference string `json:"pull_reference,omitempty"`
	} `json:"resolved_image,omitempty"`
	Runtime *n1Runtime `json:"runtime,omitempty"`
}

type n1Runtime struct {
	Revisions []struct {
		RevisionID  string `json:"revision_id"`
		Active      bool   `json:"active"`
		Desired     bool   `json:"desired"`
		Preparation string `json:"preparation"`
		Readiness   string `json:"readiness"`
	} `json:"revisions"`
	Replicas []struct {
		ReplicaID      string     `json:"replica_id"`
		RevisionID     string     `json:"revision_id"`
		AllocationID   string     `json:"allocation_id,omitempty"`
		Generation     int64      `json:"generation"`
		Phase          string     `json:"phase"`
		StartupPhase   string     `json:"startup_phase,omitempty"`
		CapacitySlots  int        `json:"capacity_slots"`
		HeldSlots      int        `json:"held_slots"`
		AvailableSlots int        `json:"available_slots"`
		LaunchedAt     *time.Time `json:"launched_at,omitempty"`
	} `json:"replicas"`
	Allocations []struct {
		AllocationID       string     `json:"allocation_id"`
		RevisionID         string     `json:"revision_id"`
		Phase              string     `json:"phase"`
		ReleaseRequestedAt *time.Time `json:"release_requested_at,omitempty"`
	} `json:"allocations"`
	RecentFailures []struct {
		Kind       string    `json:"kind"`
		Revision   string    `json:"revision"`
		Replica    string    `json:"replica"`
		Generation int64     `json:"generation"`
		Phase      string    `json:"phase"`
		Reason     string    `json:"reason"`
		At         time.Time `json:"at"`
		Output     string    `json:"untrusted_app_output,omitempty"`
		Allocation string    `json:"allocation,omitempty"`
	} `json:"recent_failures"`
	PlacementBlocked *struct {
		Revision string    `json:"revision_id"`
		Reason   string    `json:"reason"`
		Since    time.Time `json:"since"`
		LastSeen time.Time `json:"last_seen"`
	} `json:"placement_blocked,omitempty"`
	CleanupPendingAllocations int        `json:"cleanup_pending_allocations"`
	ReplicasTruncated         bool       `json:"replicas_truncated"`
	AllocationsTruncated      bool       `json:"allocations_truncated"`
	DetachedSessions          int        `json:"detached_sessions,omitempty"`
	NextReconnectDeadline     *time.Time `json:"next_reconnect_deadline,omitempty"`
}

// fillAll sets every exported field reachable from v to a non-zero value, with one element in
// every slice and map, so the encoded reply carries every field the server can send.
func fillAll(v reflect.Value, depth int) {
	if depth > 8 {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		fillAll(v.Elem(), depth+1)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)))
			return
		}
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fillAll(v.Field(i), depth+1)
			}
		}
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			v.SetBytes([]byte("bytes"))
			return
		}
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillAll(v.Index(0), depth+1)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillAll(key, depth+1)
		fillAll(value, depth+1)
		m.SetMapIndex(key, value)
		v.Set(m)
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	}
}

// TestN1CLIDecodesTheCurrentRuntimeStatus: the previous CLI release decodes every field the
// current API can put in the runtime status reply, and reads the same values the deploy wait
// uses.
func TestN1CLIDecodesTheCurrentRuntimeStatus(t *testing.T) {
	var current appdir.OrgApp
	fillAll(reflect.ValueOf(&current).Elem(), 0)
	current.ActiveRevision, current.DesiredRevision, current.AvailableSlots = "rev_2", "rev_2", 3
	raw, err := json.Marshal(map[string]any{"ok": true, "data": current})
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Data n1OrgApp `json:"data"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("the previous CLI release cannot decode the current runtime status: %v\n%s", err, raw)
	}
	old := reply.Data
	if old.ActiveRevision != "rev_2" || old.DesiredRevision != "rev_2" || old.AvailableSlots != 3 || old.Runtime == nil ||
		len(old.Runtime.Replicas) != 1 || old.Runtime.Replicas[0].Phase != "x" || old.Runtime.PlacementBlocked == nil ||
		len(old.Runtime.RecentFailures) != 1 || old.Runtime.RecentFailures[0].At.IsZero() {
		t.Fatalf("the previous CLI release read different values: %+v", old)
	}
}

// TestDeployWaitSurvivesAnAPIServerRestart runs the real deploy wait (cliDeploySteps over HTTP)
// against an API that is stopped mid-wait, refuses connections for a while and comes back as a
// new process on the same address, the way a release restarts it.
func TestDeployWaitSurvivesAnAPIServerRestart(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	var polls atomic.Int32
	reply := func(live bool) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/orgs/org_a/apps/my-app?view=runtime" || r.Header.Get("Authorization") != "Bearer fixture-key" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			polls.Add(1)
			status := startingStatus("image_pull")
			if live {
				status = readyStatus()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": status})
		})
	}
	before := &http.Server{Handler: reply(false), ReadHeaderTimeout: time.Second}
	go func() { _ = before.Serve(ln) }()
	restarted := make(chan *http.Server, 1)
	go func() {
		for polls.Load() < 2 {
			time.Sleep(5 * time.Millisecond)
		}
		_ = before.Close() // the old process exits; its connections close
		time.Sleep(150 * time.Millisecond)
		again, err := net.Listen("tcp", addr)
		if err != nil {
			t.Errorf("listen again: %v", err)
			restarted <- nil
			return
		}
		after := &http.Server{Handler: reply(true), ReadHeaderTimeout: time.Second}
		go func() { _ = after.Serve(again) }()
		restarted <- after
	}()
	t.Setenv("SEMA_API_KEY", "fixture-key")
	plan := testDeployPlan(t, writeDeployProject(t, nil, nil))
	plan.poll, plan.timeout = 20*time.Millisecond, 10*time.Second
	var out bytes.Buffer
	status, err := waitForDeploy(context.Background(), plan, cliDeploySteps{base: "http://" + addr}, deployedStatus{}, newDeployView(&out))
	if after := <-restarted; after != nil {
		defer func() { _ = after.Close() }()
	}
	if err != nil || !deployIsLive(status) {
		t.Fatalf("wait across a restart: %v %+v\n%s", err, status.OrgAppStatus, out.String())
	}
	if !strings.Contains(out.String(), "status read failed") {
		t.Fatalf("the restart was not visible in the wait:\n%s", out.String())
	}
	t.Logf("polls: %d", polls.Load())
}
