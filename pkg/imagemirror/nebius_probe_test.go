package imagemirror

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/semaphoreinf/platform/pkg/provider/nebiusprov"
)

// The Nebius registry half of the placement copy probe (R6 s5-20261122-1526-cecc). A random
// image on a loopback registry is mirrored into the real placement registry with the controller
// service account's IAM tokens, exactly as cmd/sema-app's placementImageMirror does, then
// deleted and verified gone. The driver is infra/validation/nebius_copy_probe.py.

type mirrorProbeStep struct {
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type mirrorProbeReport struct {
	Repository string            `json:"repository"`
	Image      string            `json:"image,omitempty"`
	Steps      []mirrorProbeStep `json:"steps"`
	Cleaned    bool              `json:"cleaned"`
}

func (r *mirrorProbeReport) record(name string, err error) {
	step := mirrorProbeStep{Name: name, OK: err == nil}
	if err != nil {
		step.Error = err.Error()
	}
	r.Steps = append(r.Steps, step)
}

func TestNebiusRegistryMirrorProbe(t *testing.T) {
	repo, keyFile, reportPath := os.Getenv("SEMA_NEBIUS_PROBE_REPOSITORY"), os.Getenv("SEMA_NEBIUS_SERVICE_ACCOUNT_FILE"), os.Getenv("SEMA_NEBIUS_PROBE_MIRROR_REPORT")
	if repo == "" {
		t.Skip("operator probe: run infra/validation/nebius_copy_probe.py")
	}
	if !strings.HasPrefix(repo, "cr.") || !strings.Contains(repo, ".nebius.cloud/") || keyFile == "" || reportPath == "" {
		t.Fatal("probe needs a cr.<region>.nebius.cloud repository, the service account file and a report path")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	report := &mirrorProbeReport{Repository: repo}
	defer func() {
		encoded, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(reportPath, append(encoded, '\n'), 0o600); err != nil {
			t.Errorf("probe report: %v", err)
		}
		for _, s := range report.Steps {
			t.Logf("%-20s ok=%v %s", s.Name, s.OK, s.Error)
		}
	}()

	initCtx, initCancel := context.WithTimeout(ctx, 30*time.Second)
	tokens, err := nebiusprov.NewSDK(initCtx, keyFile)
	initCancel()
	report.record("service-account-sdk", err)
	if err != nil {
		report.Cleaned = true // nothing was written
		return
	}
	target := nebiusprov.RegistryTokenAuth{Source: tokens}
	_, err = target.Authorization()
	report.record("registry-token", err)

	source := newRecordingRegistry(t)
	ref := pushRandom(t, ctx, source, "platform/probe", "platform-user")
	m, err := New(Config{SourceAuth: basic("platform-user"), Target: repo, TargetAuth: target})
	if err != nil {
		t.Fatal(err)
	}
	mirrored, err := m.Mirror(ctx, ref.String())
	report.record("mirror", err)
	report.Image = mirrored

	// Delete whatever may have been written under this digest, then verify it is gone.
	dst := m.target.Digest(ref.DigestStr()).String()
	err = m.Delete(ctx, dst)
	report.record("delete", err)
	gone, err := imageGone(ctx, m, dst)
	report.record("verify-gone", err)
	report.Cleaned = gone
	if !gone {
		t.Errorf("mirrored probe image may remain: %s", dst)
	}
}

// imageGone reports whether the placement repository no longer serves the digest.
func imageGone(ctx context.Context, m *Mirror, ref string) (bool, error) {
	d, err := name.NewDigest(ref, m.opts...)
	if err != nil {
		return false, err
	}
	_, err = remote.Head(d, remote.WithContext(ctx), remote.WithAuth(m.cfg.TargetAuth), remote.WithTransport(m.cfg.Transport))
	var terr *transport.Error
	if errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound {
		return true, nil
	}
	if err == nil {
		return false, errors.New("the probe image is still served")
	}
	return false, err
}
