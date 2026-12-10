package main

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"
)

type deployPhase struct {
	Name           string   `json:"name"`
	Parent         string   `json:"parent,omitempty"`
	StartedSeconds float64  `json:"started_seconds"`
	Seconds        *float64 `json:"seconds,omitempty"`
	Outcome        string   `json:"outcome"`
}

// deployTrace records timings and identities without request payloads or credentials.
// Ready and useful output have distinct boundaries. A workload probe supplies useful output.
type deployTrace struct {
	Version         int           `json:"schema_version"`
	ID              string        `json:"attempt_id"`
	StartedAt       time.Time     `json:"started_at"`
	Org             string        `json:"org_id,omitempty"`
	App             string        `json:"app,omitempty"`
	AppID           string        `json:"app_id,omitempty"`
	Revision        string        `json:"revision_id,omitempty"`
	ImportJob       string        `json:"artifact_import_job,omitempty"`
	RemoteOperation string        `json:"remote_operation_id,omitempty"`
	BuildJob        string        `json:"build_job_id,omitempty"`
	Source          string        `json:"source_sha256,omitempty"`
	PublishedImage  string        `json:"published_image,omitempty"`
	Artifact        string        `json:"artifact_id,omitempty"`
	SpecSHA256      string        `json:"spec_sha256,omitempty"`
	Outcome         string        `json:"outcome"`
	ElapsedSeconds  float64       `json:"elapsed_seconds"`
	ReadySeconds    *float64      `json:"ready_seconds,omitempty"`
	Phases          []deployPhase `json:"phases"`
	path            string
	began           time.Time
	diag            io.Writer
	writeWarned     bool
}

func newDeployTrace(dir, reportPath string, diag io.Writer) *deployTrace {
	started := time.Now()
	t := &deployTrace{Version: 1, ID: "deploy_" + rand.Text(), StartedAt: started.UTC(),
		began: started, Outcome: "in_progress", Phases: []deployPhase{}, diag: diag}
	if reportPath == "" {
		reportPath = filepath.Join(dir, ".sema", "deployments", t.ID+".json")
	}
	t.path = reportPath
	return t
}

func (t *deployTrace) checkpoint() {
	if t == nil {
		return
	}
	t.ElapsedSeconds = time.Since(t.began).Seconds()
	data, err := json.MarshalIndent(t, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(t.path), 0o700)
	}
	if err == nil {
		err = writeFileAtomic(t.path, append(data, '\n'), 0o600)
	}
	if err != nil && !t.writeWarned {
		say(t.diag, "Could not save deployment timing report: %v", err)
		t.writeWarned = true
	}
}

func (t *deployTrace) phase(name string) func(error) {
	if t == nil {
		return func(error) {}
	}
	began := time.Now()
	index := len(t.Phases)
	parent := ""
	for i := index - 1; i >= 0; i-- {
		if t.Phases[i].Outcome == "in_progress" {
			parent = t.Phases[i].Name
			break
		}
	}
	t.Phases = append(t.Phases, deployPhase{Name: name, Parent: parent, StartedSeconds: began.Sub(t.began).Seconds(), Outcome: "in_progress"})
	t.checkpoint()
	return func(err error) {
		elapsed := time.Since(began).Seconds()
		t.Phases[index].Seconds = &elapsed
		t.Phases[index].Outcome = "complete"
		if err != nil {
			t.Phases[index].Outcome = "failed"
		}
		t.checkpoint()
	}
}

func (t *deployTrace) status(status deployedStatus) {
	if t == nil {
		return
	}
	t.AppID, t.Revision, t.SpecSHA256 = status.AppID, status.DesiredRevision, status.SpecSHA256
	if deployIsLive(status) {
		t.Revision = status.ActiveRevision
	}
}
