package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
)

// Payload counters describe PUT calls and positive replies, not wire bytes or billing.
// A PUT without confirmation may still have committed; the next invocation reads server offsets.
type artifactUploadReport struct {
	Version          int                      `json:"schema_version"`
	ID               string                   `json:"attempt_id"`
	Org              string                   `json:"org_id"`
	App              string                   `json:"app"`
	Artifact         string                   `json:"artifact_id"`
	StartedAt        time.Time                `json:"started_at"`
	ElapsedSeconds   float64                  `json:"elapsed_seconds"`
	Outcome          string                   `json:"outcome"`
	Restart          bool                     `json:"restart"`
	InitialComplete  bool                     `json:"initial_complete"`
	InitialFiles     []appartifact.UploadFile `json:"initial_files"`
	Complete         bool                     `json:"complete"`
	PutAttempts      int                      `json:"put_attempts"`
	AcceptedPUTs     int                      `json:"accepted_puts"`
	AttemptedBytes   int64                    `json:"attempted_payload_bytes"`
	AcceptedBytes    int64                    `json:"accepted_payload_bytes"`
	UnconfirmedPUTs  int                      `json:"unconfirmed_puts"`
	UnconfirmedBytes int64                    `json:"unconfirmed_payload_bytes"`
	path             string
	began            time.Time
}

func newArtifactUploadReport(path, org, app, artifact string, restart bool) (*artifactUploadReport, error) {
	if path == "" {
		return nil, nil
	}
	now := time.Now()
	r := &artifactUploadReport{Version: 1, ID: "upload_" + rand.Text(), Org: org, App: app,
		Artifact: artifact, StartedAt: now.UTC(), Outcome: "in_progress", Restart: restart,
		InitialFiles: []appartifact.UploadFile{}, path: path, began: now}
	return r, r.save()
}

func (r *artifactUploadReport) save() error {
	if r == nil {
		return nil
	}
	r.ElapsedSeconds = time.Since(r.began).Seconds()
	r.UnconfirmedPUTs, r.UnconfirmedBytes = r.PutAttempts-r.AcceptedPUTs, r.AttemptedBytes-r.AcceptedBytes
	raw, err := json.MarshalIndent(r, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(r.path), 0o700)
	}
	if err == nil {
		err = writeFileAtomic(r.path, append(raw, '\n'), 0o600)
	}
	if err != nil {
		return errors.New("could not save artifact upload report")
	}
	return nil
}

func (r *artifactUploadReport) finish(err error) error {
	if r == nil {
		return nil
	}
	r.Outcome = "failed"
	if err == nil && r.Complete {
		r.Outcome = "complete"
	}
	return r.save()
}

func (r *artifactUploadReport) put(size int, send func() error) error {
	if r == nil {
		return send()
	}
	r.PutAttempts++
	r.AttemptedBytes += int64(size)
	if err := r.save(); err != nil {
		return err
	}
	err := send()
	if err == nil {
		r.AcceptedPUTs++
		r.AcceptedBytes += int64(size)
	}
	return errors.Join(err, r.save())
}

// readArtifactUploadReport reads back a saved upload report; nil when it is missing or
// unreadable, so callers show no detail rather than a guess.
func readArtifactUploadReport(path string) *artifactUploadReport {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var report artifactUploadReport
	if json.Unmarshal(raw, &report) != nil || report.Version == 0 {
		return nil
	}
	return &report
}
