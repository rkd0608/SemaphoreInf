package appspec

import (
	"fmt"
	"regexp"
	"strconv"
)

// DriverCUDA is the newest CUDA each NVIDIA Linux driver branch supports, from NVIDIA's CUDA
// toolkit release notes (minimum driver per toolkit): R575 runs CUDA 12.9, R580 13.0, R590
// 13.1 and R595 13.2. A worker image's pinned driver decides its placement's catalog
// "cuda.driver_max" (ADR-148); a branch missing here is refused rather than guessed, so adding a
// driver means adding its row after reading NVIDIA's notes. The table is mirrored in
// infra/worker-ami/gpu/driver-cuda.json for the image and catalog tooling; a test keeps them equal.
var DriverCUDA = map[int]CUDAVersion{
	575: {12, 9},
	580: {13, 0},
	590: {13, 1},
	595: {13, 2},
}

var driverVersionText = regexp.MustCompile(`^([0-9]{3})\.[0-9]{1,3}(?:\.[0-9]{1,3})?$`)

// DriverCUDAMax returns the newest CUDA an exact driver version such as "575.57.08" supports.
func DriverCUDAMax(driver string) (CUDAVersion, error) {
	m := driverVersionText.FindStringSubmatch(driver)
	if m == nil {
		return CUDAVersion{}, fmt.Errorf("invalid NVIDIA driver version %q", driver)
	}
	branch, _ := strconv.Atoi(m[1])
	v, ok := DriverCUDA[branch]
	if !ok {
		return CUDAVersion{}, fmt.Errorf("NVIDIA driver branch R%d has no recorded CUDA maximum; add it to appspec.DriverCUDA from NVIDIA's release notes", branch)
	}
	return v, nil
}

// Runs reports whether a driver supporting CUDA up to v runs an image built for image. CUDA
// minor-version compatibility lets any driver of the same major run a newer minor build (with
// NVIDIA's documented PTX limits), so only the major decides, as the deploy preflight does.
func (v CUDAVersion) Runs(image CUDAVersion) bool {
	return v.IsZero() || image.IsZero() || image.Major <= v.Major
}
