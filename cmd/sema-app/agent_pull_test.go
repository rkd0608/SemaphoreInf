package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestAgentPullUsesThePlacementCredentialForItsMirror(t *testing.T) {
	manifest := "sha256:" + strings.Repeat("a", 64)
	spec := appspec.Spec{Image: "registry.example.test/team/voice@sha256:" + strings.Repeat("b", 64)}
	verified := appspec.ResolvedImage{
		Reference: "registry.example.test/team/voice@" + manifest, ConfigDigest: "sha256:" + strings.Repeat("c", 64),
		Platform: appspec.ExactImagePlatform,
	}
	mirror := verified
	mirror.PullReference = "cr.eu-north1.nebius.cloud/reg/voice@" + manifest
	var pulled []string
	var used appsecret.RegistryAuth
	pull := func(_ context.Context, _ string, image string, auth appsecret.RegistryAuth) error {
		pulled, used = append(pulled, image), auth
		return nil
	}
	placement := agent.PlacementRegistryAuth(func(image string) (appsecret.RegistryAuth, bool, error) {
		if !strings.HasPrefix(image, "cr.eu-north1.nebius.cloud/") {
			return appsecret.RegistryAuth{}, false, nil
		}
		return appsecret.RegistryAuth{Server: "cr.eu-north1.nebius.cloud", Username: "iam", Token: "vm-token"}, true, nil
	})
	ctx := t.Context()

	// A Nebius worker with a mirror pulls the mirror with its VM credential.
	if err := agentPull(nil, placement, pull)(ctx, appdir.AppRecord{ResolvedImage: &mirror}, spec); err != nil {
		t.Fatal(err)
	}
	if len(pulled) != 1 || pulled[0] != mirror.PullReference || used.Token != "vm-token" {
		t.Fatalf("mirror pull %v %+v", pulled, used)
	}
	// Without a mirror, or on a worker with no placement credential, nothing is pulled here and
	// the runtime pulls on create, as before.
	for name, run := range map[string]func() error{
		"no mirror": func() error {
			return agentPull(nil, placement, pull)(ctx, appdir.AppRecord{ResolvedImage: &verified}, spec)
		},
		"no source": func() error { return agentPull(nil, nil, pull)(ctx, appdir.AppRecord{ResolvedImage: &mirror}, spec) },
	} {
		if err := run(); err != nil || len(pulled) != 1 {
			t.Fatalf("%s: %v pulls=%v", name, err, pulled)
		}
	}
	// A mirror with another digest is refused before any credential is read or pull made.
	bad := mirror
	bad.PullReference = "cr.eu-north1.nebius.cloud/reg/voice@sha256:" + strings.Repeat("d", 64)
	if err := agentPull(nil, placement, pull)(ctx, appdir.AppRecord{ResolvedImage: &bad}, spec); err == nil || len(pulled) != 1 {
		t.Fatalf("foreign mirror: %v pulls=%v", err, pulled)
	}
	// A missing VM token fails the start instead of falling back to an anonymous pull.
	failing := agent.PlacementRegistryAuth(func(string) (appsecret.RegistryAuth, bool, error) {
		return appsecret.RegistryAuth{}, true, errors.New("no token")
	})
	if err := agentPull(nil, failing, pull)(ctx, appdir.AppRecord{ResolvedImage: &mirror}, spec); err == nil || len(pulled) != 1 {
		t.Fatalf("missing token: %v pulls=%v", err, pulled)
	}
}

func TestAgentPullJoinsTheWorkersImagePrefetch(t *testing.T) {
	manifest := "sha256:" + strings.Repeat("a", 64)
	spec := appspec.Spec{Image: "registry.example.test/team/voice@sha256:" + strings.Repeat("b", 64)}
	mirror := appspec.ResolvedImage{
		Reference: "registry.example.test/team/voice@" + manifest, ConfigDigest: "sha256:" + strings.Repeat("c", 64),
		Platform: appspec.ExactImagePlatform, PullReference: "cr.eu-north1.nebius.cloud/reg/voice@" + manifest,
	}
	placement := agent.PlacementRegistryAuth(func(string) (appsecret.RegistryAuth, bool, error) {
		return appsecret.RegistryAuth{Server: "cr.eu-north1.nebius.cloud", Username: "iam", Token: "vm-token"}, true, nil
	})
	for name, tc := range map[string]struct {
		prefetchErr error
		present     error
		wantPulls   int
	}{
		"prefetched image is not pulled again": {wantPulls: 0},
		"failed prefetch is pulled again":      {prefetchErr: errors.New("reset"), wantPulls: 1},
		"vanished image is pulled again":       {present: errors.New("gone"), wantPulls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			prefetch := agent.NewImagePrefetchWith(placement, nil,
				func(context.Context, string, string, appsecret.RegistryAuth) error { return tc.prefetchErr },
				func(context.Context, string) error { return tc.present })
			if !prefetch.Start(t.Context(), &mirror, spec.Image) {
				t.Fatal("prefetch did not start")
			}
			var pulls int
			pull := func(context.Context, string, string, appsecret.RegistryAuth) error { pulls++; return nil }
			if err := agentPullWith(nil, placement, prefetch, pull)(t.Context(), appdir.AppRecord{ResolvedImage: &mirror}, spec); err != nil {
				t.Fatal(err)
			}
			if pulls != tc.wantPulls {
				t.Fatalf("pulls = %d, want %d", pulls, tc.wantPulls)
			}
		})
	}
	// A mirror with another digest is refused even when a prefetch ran.
	prefetch := agent.NewImagePrefetchWith(placement, nil,
		func(context.Context, string, string, appsecret.RegistryAuth) error { return nil },
		func(context.Context, string) error { return nil })
	prefetch.Start(t.Context(), &mirror, spec.Image)
	bad := mirror
	bad.PullReference = "cr.eu-north1.nebius.cloud/reg/voice@sha256:" + strings.Repeat("d", 64)
	if err := agentPullWith(nil, placement, prefetch, agent.PullWithAuth)(t.Context(), appdir.AppRecord{ResolvedImage: &bad}, spec); err == nil {
		t.Fatal("foreign mirror accepted")
	}
}
