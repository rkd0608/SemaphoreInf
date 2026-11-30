package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func inspectionShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func inspectionReplica(t *testing.T, mutate func(map[string]any)) (*AppReplica, string) {
	t.Helper()
	root := t.TempDir()
	spec := echoSpec(t)
	spec.Image = "registry.example/echo@sha256:" + strings.Repeat("1", 64)
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{Path: "weights", Size: 4, SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("data")))}}}
	source := filepath.Join(root, "input")
	storePath := filepath.Join(root, "store")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(storePath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "weights"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := appartifact.OpenLocal(storePath)
	if err != nil {
		t.Fatal(err)
	}
	org := "org_" + strings.Repeat("1", 64)
	if _, err := store.Prepare(t.Context(), org, spec, source); err != nil {
		t.Fatal(err)
	}
	artifactSource, err := store.Verify(t.Context(), org, spec)
	if err != nil {
		t.Fatal(err)
	}
	config := "sha256:" + strings.Repeat("2", 64)
	volume := "fixture-private-volume"
	profile := goodInspection()
	details := map[string]any{"Image": config, "Config": profile.Config, "HostConfig": profile.HostConfig, "Mounts": []any{
		map[string]any{"Type": "bind", "Source": artifactSource, "Destination": spec.Artifacts.MountPath, "RW": false},
		map[string]any{"Type": "volume", "Name": volume, "Source": "/runtime/volumes/fixture", "Destination": runtimeSecretPath, "RW": false},
	}}
	if mutate != nil {
		mutate(details)
	}
	files := map[string]any{"full.json": []any{details}, "mounts.json": details["Mounts"]}
	for name, data := range files {
		raw, _ := json.Marshal(data)
		if err := os.WriteFile(filepath.Join(root, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "image"), []byte(details["Image"].(string)), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "calls")
	script := `#!/bin/sh
case "$1" in
 rm) exit 0 ;;
 create) printf '%064d\n' 1 ;;
 inspect)
  printf '%s\n' inspect >> ` + inspectionShellQuote(log) + `
  /bin/sleep 0.02
  case "${5-}" in
   '{{.Image}}') cat ` + inspectionShellQuote(filepath.Join(root, "image")) + ` ;;
   '{{json .Mounts}}') cat ` + inspectionShellQuote(filepath.Join(root, "mounts.json")) + ` ;;
   *) cat ` + inspectionShellQuote(filepath.Join(root, "full.json")) + ` ;;
  esac ;;
 *) exit 1 ;;
esac
`
	docker := filepath.Join(root, "docker")
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	replica, err := NewAppReplica(spec, AppReplicaOptions{HostPort: 18765, Docker: docker, ResolvedImage: &appspec.ResolvedImage{Reference: spec.Image, ConfigDigest: config, Platform: appspec.ExactImagePlatform}, ArtifactStore: store, Organization: org, LoadSecrets: func(context.Context) ([]appsecret.RuntimeSecret, error) { return nil, nil }})
	if err != nil {
		t.Fatal(err)
	}
	replica.secretVolume = volume
	return replica, log
}
func TestRecycleInspectionComparison(t *testing.T) {
	replica, log := inspectionReplica(t, nil)
	began := time.Now()
	if err := replica.createContainer(t.Context(), func(context.Context, appcontrol.StartupPhase) error { return nil }, false); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(began)
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	count := strings.Count(string(calls), "inspect\n")
	expected := 1
	if raw := os.Getenv("SEMA_TEST_INSPECTION_EXPECTED"); raw != "" {
		expected, err = strconv.Atoi(raw)
		if err != nil {
			t.Fatal(err)
		}
	}
	if count != expected {
		t.Fatalf("inspect calls %d, expected %d", count, expected)
	}
	if replica.RunningImage() != replica.opts.ResolvedImage.ConfigDigest {
		t.Fatal("image identity was not recorded")
	}
	t.Logf("inspection_sample elapsed_ms=%.3f inspect_calls=%d injected_delay_ms_per_inspect=20", float64(elapsed.Microseconds())/1000, count)
}

func TestRecycleInspectionPreservesAllValidationGates(t *testing.T) {
	for _, test := range []string{"image", "bind-source", "secret-volume", "writable", "unknown-access", "duplicate", "overlap", "unexpected-mount", "privileged", "missing-mount"} {
		t.Run(test, func(t *testing.T) {
			replica, _ := inspectionReplica(t, func(details map[string]any) {
				mounts := details["Mounts"].([]any)
				switch test {
				case "image":
					details["Image"] = "sha256:" + strings.Repeat("9", 64)
				case "bind-source":
					mounts[0].(map[string]any)["Source"] = "/unverified/source"
				case "secret-volume":
					mounts[1].(map[string]any)["Name"] = "another-app-volume"
				case "writable":
					mounts[0].(map[string]any)["RW"] = true
				case "unknown-access":
					delete(mounts[0].(map[string]any), "RW")
				case "duplicate":
					details["Mounts"] = append(mounts, mounts[0])
				case "overlap":
					details["Mounts"] = append(mounts, map[string]any{"Type": "bind", "Source": "/other", "Destination": appspec.ArtifactMountRoot + "/nested", "RW": false})
				case "unexpected-mount":
					details["Mounts"] = append(mounts, map[string]any{"Type": "bind", "Source": "/other", "Destination": "/outside-profile", "RW": false})
				case "privileged":
					profile := goodInspection()
					profile.HostConfig.Privileged = true
					details["HostConfig"] = profile.HostConfig
				case "missing-mount":
					details["Mounts"] = mounts[1:]
				}
			})
			if err := replica.createContainer(t.Context(), func(context.Context, appcontrol.StartupPhase) error { return nil }, false); err == nil {
				t.Fatal("invalid container was accepted")
			}
		})
	}
}
func TestRecycleInspectionRejectsMalformedSnapshots(t *testing.T) {
	for _, raw := range []string{"", `null`, `{}`, `[null]`, `[{},{}]`, `[{"Mounts":"invalid"}]`, `[{"Mounts":[{"RW":"false"}]}]`} {
		if _, err := parseContainerSnapshot([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestRecycleInspectionIsFreshForEveryReplacement(t *testing.T) {
	replica, log := inspectionReplica(t, nil)
	observe := func(context.Context, appcontrol.StartupPhase) error { return nil }
	if err := replica.createContainer(t.Context(), observe, false); err != nil {
		t.Fatal(err)
	}
	profilePath := filepath.Join(filepath.Dir(replica.opts.Docker), "full.json")
	raw, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	var profile []map[string]any
	if err := json.Unmarshal(raw, &profile); err != nil {
		t.Fatal(err)
	}
	profile[0]["HostConfig"].(map[string]any)["Privileged"] = true
	raw, _ = json.Marshal(profile)
	if err := os.WriteFile(profilePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := replica.replaceContainer(t.Context()); err == nil || !strings.Contains(err.Error(), "profile violated") {
		t.Fatal("replacement trusted an older snapshot", err)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(calls), "inspect\n") != 2 {
		t.Fatal("replacement did not inspect afresh")
	}
}
