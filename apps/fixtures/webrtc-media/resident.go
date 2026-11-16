package main

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// This fixture has one slot. The saved color survives the signaling and media peers.
type residentSession struct {
	id    string
	epoch int64
	phase string
	saved string
	done  chan struct{}
}

func (f *fixture) lifecycle(w http.ResponseWriter, r *http.Request) {
	var cmd appcontrol.ResidentCommand
	if json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&cmd) != nil || !appcontrol.ValidSessionID(cmd.SessionID) {
		http.Error(w, "invalid command", http.StatusBadRequest)
		return
	}
	if !f.applyLifecycle(r, cmd) {
		http.Error(w, "stale or busy attachment", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(cmd)
}

func (f *fixture) applyLifecycle(r *http.Request, cmd appcontrol.ResidentCommand) bool {
	f.residentMu.Lock()
	state := &f.resident
	if cmd.Action == appcontrol.ResidentStart {
		defer f.residentMu.Unlock()
		if state.id != "" || cmd.AttachmentEpoch != 1 {
			return false
		}
		*state = residentSession{id: cmd.SessionID, epoch: 1, phase: "attached"}
		return true
	}
	done := state.done
	f.residentMu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-r.Context().Done():
			return false
		}
	}
	f.residentMu.Lock()
	defer f.residentMu.Unlock()
	if state.id != cmd.SessionID || state.done != done {
		return false
	}
	switch {
	case cmd.Action == appcontrol.ResidentResume && state.phase == "detached" && cmd.AttachmentEpoch == state.epoch+1:
		state.epoch, state.phase, state.done = cmd.AttachmentEpoch, "attached", nil
	case cmd.Action == appcontrol.ResidentDetach && state.phase == "attached" && cmd.AttachmentEpoch == state.epoch:
		state.phase = "detached"
	case cmd.Action == appcontrol.ResidentEnd && cmd.AttachmentEpoch == state.epoch:
		state.phase, state.saved = "ended", ""
	default:
		return false
	}
	return true
}

func (f *fixture) openResident(id string, epoch int64) chan struct{} {
	f.residentMu.Lock()
	defer f.residentMu.Unlock()
	state := &f.resident
	if state.id != id || state.epoch != epoch || state.phase != "attached" || state.done != nil {
		return nil
	}
	state.done = make(chan struct{})
	return state.done
}

func (f *fixture) residentColor(id string, epoch int64, input string) string {
	f.residentMu.Lock()
	defer f.residentMu.Unlock()
	state := &f.resident
	if state.id != id || state.epoch != epoch || state.phase != "attached" {
		return ""
	}
	switch input {
	case "retain:blue":
		state.saved = "blue"
		return state.saved
	case "followup":
		return state.saved
	default:
		return ""
	}
}
