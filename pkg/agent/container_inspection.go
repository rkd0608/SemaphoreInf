package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// preparedMount keeps an absent access-mode field distinct from a verified false.
// The secret helper has its own container and must still be inspected separately.
type preparedMount struct {
	Type, Name, Source, Destination string
	RW                              *bool
}
type containerSnapshot struct {
	Image   string
	Mounts  []preparedMount
	profile containerInspection
}

func (r *AppReplica) inspectContainerSnapshot(ctx context.Context) (containerSnapshot, error) {
	out, err := r.docker(ctx, "inspect", "--type", "container", r.container)
	if err != nil {
		return containerSnapshot{}, fmt.Errorf("app replica: inspect created container: %w", err)
	}
	return parseContainerSnapshot([]byte(out))
}
func parseContainerSnapshot(raw []byte) (containerSnapshot, error) {
	var objects []json.RawMessage
	var snapshot containerSnapshot
	if json.Unmarshal(raw, &objects) != nil || len(objects) != 1 {
		return snapshot, errors.New("app replica: unreadable container inspection")
	}
	object := bytes.TrimSpace(objects[0])
	if len(object) == 0 || object[0] != '{' {
		return snapshot, errors.New("app replica: unreadable container inspection")
	}
	// Decode both validation views from the SAME runtime observation. No snapshot is
	// retained across create/recycle, and no artifact-content verification is skipped.
	if json.Unmarshal(objects[0], &snapshot) != nil || json.Unmarshal(objects[0], &snapshot.profile) != nil {
		return containerSnapshot{}, errors.New("app replica: unreadable container inspection")
	}
	return snapshot, nil
}
func verifyPreparedMount(mounts []preparedMount, kind, source, target string, readonly bool) error {
	count := 0
	for _, mount := range mounts {
		if strings.HasPrefix(mount.Destination, target+"/") {
			return errors.New("app replica: another mount overlaps the prepared files")
		}
		if mount.Destination == target {
			actual := mount.Source
			if kind == "volume" {
				actual = mount.Name
			}
			if mount.Type != kind || actual != source || mount.RW == nil || *mount.RW == readonly {
				return errors.New("app replica: mount differs from the prepared source or access mode")
			}
			count++
		}
	}
	if count != 1 {
		return errors.New("app replica: expected one verified prepared mount")
	}
	return nil
}
