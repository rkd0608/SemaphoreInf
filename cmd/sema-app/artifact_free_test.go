package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestArtifactFreeWorkerVerifiesSpecWithoutMaterializing(t *testing.T) {
	raw, err := os.ReadFile("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"valid", "wrong-spec", "invented-manifest", "unexpected-grant"} {
		t.Run(mode, func(t *testing.T) {
			input := appapi.WorkerArtifactDelivery{WorkerArtifactInput: appdir.WorkerArtifactInput{Allocation: "worker", App: spec.Name, Spec: raw, SpecSHA256: digest, ExpiresAt: time.Now().Add(time.Minute)}}
			switch mode {
			case "wrong-spec":
				input.SpecSHA256 = "wrong"
			case "invented-manifest":
				input.ArtifactSHA256 = "unexpected"
			case "unexpected-grant":
				input.Grants = []appartifact.ObjectGrant{{}}
			}
			image := &appspec.ResolvedImage{Reference: "registry.example.test/team/echo@sha256:feed", PullReference: "cr.example.test/echo@sha256:feed"}
			input.Image = image
			verified, started := false, false
			start := func(got *appspec.ResolvedImage, source string) {
				// The pull starts from the delivered image before the bundle is verified.
				if got == nil || got.PullReference != image.PullReference || source != spec.Image || verified {
					t.Errorf("image start %+v %q verified=%v", got, source, verified)
				}
				started = true
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/worker-enrollment/worker/artifacts":
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": input})
				case "/v1/worker-enrollment/worker/artifacts/verified":
					var result appdir.ArtifactPreparationResult
					if json.NewDecoder(r.Body).Decode(&result) != nil || result.SpecSHA256 != digest || result.ArtifactSHA256 != "" {
						t.Error("incorrect verification receipt")
					}
					verified = true
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			t.Setenv("SEMA_API_URL", server.URL)
			_, err := prepareWorkerArtifact(t.Context(), nil, "worker", "aw_fixture", start)
			if mode == "valid" {
				if err != nil || !verified || !started {
					t.Fatalf("artifact-free verification: %v verified=%v", err, verified)
				}
			} else if err == nil || verified {
				t.Fatalf("invalid input verified: %v", err)
			}
		})
	}
}
