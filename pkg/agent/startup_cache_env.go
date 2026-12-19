package agent

import (
	"path"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// startupCacheVariables are well-known library cache variables and the subfolder of the
// startup cache each points to (report §6.2 item 3). They are library conventions, not
// app-specific logic, and each is set only when the spec does not set it.
var startupCacheVariables = []struct{ name, sub string }{
	{"SEMAPHORE_CACHE_DIR", ""},
	{"XDG_CACHE_HOME", "xdg"},
	{"TRITON_CACHE_DIR", "triton"},
	{"TORCHINDUCTOR_CACHE_DIR", "torchinductor"},
	{"VLLM_CACHE_ROOT", "vllm"},
	{"FLASHINFER_WORKSPACE_BASE", "flashinfer"},
	{"CUDA_CACHE_PATH", "cuda"},
}

// StartupCacheEnv returns the default cache variables for a spec's startup cache: every
// variable the spec's own env does not set, pointing inside the cache path. A spec without a
// cache, or one that opts out, gets none.
func StartupCacheEnv(spec appspec.Spec) []string {
	if spec.Startup == nil || !spec.Startup.Cache.DefaultEnv() {
		return nil
	}
	set := map[string]bool{}
	for _, item := range spec.Env {
		key, _, _ := strings.Cut(item, "=")
		set[key] = true
	}
	root := spec.Startup.Cache.MountPath()
	var env []string
	for _, v := range startupCacheVariables {
		if set[v.name] {
			continue
		}
		env = append(env, v.name+"="+path.Join(root, v.sub))
	}
	return env
}
