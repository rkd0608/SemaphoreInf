package appspec

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// The fixtures are the exact image proofs of two public vLLM images from the 2026-12-16
// deploy: v0.35.0, built for CUDA 13.2, and the CUDA 12.9 build that replaced it.
func readProofFixture(t *testing.T, name string) (ImageProof, string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var proof ImageProof
	if err := json.Unmarshal(raw, &proof); err != nil {
		t.Fatal(err)
	}
	return proof, fmt.Sprintf("docker.io/vllm/vllm-openai@sha256:%x", sha256.Sum256(proof.Root))
}

func TestImageCUDAFromRealVLLMProofs(t *testing.T) {
	for _, tc := range []struct {
		file   string
		want   CUDAVersion
		source string
		tag    string
	}{
		{"vllm-openai-v0.35.0-cu132.image-proof.json", CUDAVersion{13, 2}, "CUDA_VERSION=13.2.1", "vllm/vllm-openai:v0.35.0"},
		{"vllm-openai-cu129.image-proof.json", CUDAVersion{12, 9}, "CUDA_VERSION=12.9.1", "vllm/vllm-openai:v5df63a7203cdb9328d824a27b682e77c7b9928be-cu129"},
	} {
		proof, ref := readProofFixture(t, tc.file)
		if _, err := proof.Resolve(ref); err != nil {
			t.Fatalf("%s: fixture does not verify: %v", tc.file, err)
		}
		got, err := proof.CUDA()
		if err != nil || got == nil || got.Version != tc.want || got.Source != tc.source || got.Tag != tc.tag {
			t.Fatalf("%s: %+v %v", tc.file, got, err)
		}
	}
}

func TestImageCUDAFallbacksAndCPUImages(t *testing.T) {
	config := func(env []string, labels map[string]string) ImageProof {
		raw, _ := json.Marshal(map[string]any{"config": map[string]any{"Env": env, "Labels": labels}})
		return ImageProof{Config: raw}
	}
	got, err := config([]string{"NVIDIA_REQUIRE_CUDA=cuda>=12.8 brand=tesla,driver>=470,driver<471"}, nil).CUDA()
	if err != nil || got == nil || got.Version != (CUDAVersion{12, 8}) || got.Source != "NVIDIA_REQUIRE_CUDA=cuda>=12.8" {
		t.Fatalf("require fallback: %+v %v", got, err)
	}
	if got, err := config([]string{"PATH=/usr/bin"}, nil).CUDA(); err != nil || got != nil {
		t.Fatalf("CPU image: %+v %v", got, err)
	}
	if _, err := config([]string{"CUDA_VERSION=thirteen"}, nil).CUDA(); err == nil {
		t.Fatal("malformed CUDA_VERSION accepted")
	}
	got, err = config([]string{"CUDA_VERSION=13.0", "VLLM_ENABLE_CUDA_COMPATIBILITY=true"}, nil).CUDA()
	if err != nil || got == nil || !got.ForwardCompatible {
		t.Fatalf("image forward compatibility: %+v %v", got, err)
	}
	got, err = config([]string{"CUDA_VERSION=13.0"}, map[string]string{"org.opencontainers.image.version": "evil\x1b[2J: tag"}).CUDA()
	if err != nil || got == nil || got.Tag != "" {
		t.Fatalf("an unsafe label reached the tag: %+v %v", got, err)
	}
	starter, err := os.ReadFile("../../apps/starters/websocket/image-proof.json")
	if err != nil {
		t.Fatal(err)
	}
	var python ImageProof
	if err := json.Unmarshal(starter, &python); err != nil {
		t.Fatal(err)
	}
	if got, err := python.CUDA(); err != nil || got != nil {
		t.Fatalf("the CPU starter image names CUDA: %+v %v", got, err)
	}
}

func TestParseCUDAVersion(t *testing.T) {
	for in, want := range map[string]CUDAVersion{"12": {12, 0}, "12.9": {12, 9}, "13.2.1": {13, 2}} {
		if got, err := ParseCUDAVersion(in); err != nil || got != want {
			t.Errorf("%q: %+v %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "0", "v12", "12.", "12.9.1.4", "1e3"} {
		if _, err := ParseCUDAVersion(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
