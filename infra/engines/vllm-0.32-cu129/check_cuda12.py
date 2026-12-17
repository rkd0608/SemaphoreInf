"""Build-time proof that torchcodec matches the image's CUDA 12 torch (ADR-146).

Fails the image build when:
- torch or torchcodec is not the expected version;
- vLLM's audio media module (the import that crashed) or torchcodec's decoders cannot import;
- any torchcodec shared library declares or resolves a CUDA 13 library (`*.so.13`);
- the imported torchcodec is not the expected version (its own `__version__`, not only metadata);
- a torchcodec library the process actually loaded has an unresolved dependency, other than
  driver libraries the host injects. torchcodec ships one core library per FFmpeg major (4-8)
  and loads the one matching the installed FFmpeg, so the others are expected not to resolve.

Limits: ldd sees only NEEDED entries, not libraries opened later with dlopen, and the build has
no GPU, so the GPU decode path is not exercised here; the post-deploy smoke covers serving.
"""

import glob
import importlib.metadata
import os
import re
import subprocess
import sys
import sysconfig

EXPECTED = {"torch": "2.13.0+cu129", "torchcodec": "0.16.0+cu129"}
# Any CUDA/NVIDIA library soname (cudart, cublas, cudnn, nvrtc, nvrtc-builtins, nvJitLink, nvjpeg,
# npp*, nvcuvid, ...); group 2 is its major version.
CUDA_LIB = re.compile(r"lib(cu[\w-]*|nv[\w-]*|npp\w*)\.so\.(\d+)")
# Supplied by the NVIDIA driver on the GPU host, never by the image.
DRIVER_LIBS = {"libcuda.so.1", "libnvcuvid.so.1", "libnvidia-encode.so.1"}


def fail(message: str) -> None:
    """Print the reason and fail the build step."""
    print(f"check_cuda12: FAIL: {message}", file=sys.stderr)
    sys.exit(1)


def check_versions() -> None:
    """Require the exact torch and torchcodec builds."""
    for package, want in EXPECTED.items():
        got = importlib.metadata.version(package)
        print(f"check_cuda12: {package} {got}")
        if got != want:
            fail(f"{package} is {got}, expected {want}")


def check_imports() -> None:
    """Import what crashed before, and torchcodec's FFmpeg-backed core."""
    import torch
    import torchcodec
    import torchcodec.decoders
    import vllm.multimodal.media.audio

    del vllm.multimodal.media.audio, torchcodec.decoders
    print(f"check_cuda12: torch CUDA {torch.version.cuda}, torchcodec {torchcodec.__version__}")
    if torchcodec.__version__ != EXPECTED["torchcodec"]:
        fail(f"imported torchcodec is {torchcodec.__version__}, expected {EXPECTED['torchcodec']}")
    if not str(torch.version.cuda).startswith("12."):
        fail(f"torch is built for CUDA {torch.version.cuda}")


def loaded_libraries() -> set[str]:
    """Shared objects mapped into this process (after check_imports)."""
    with open("/proc/self/maps") as maps:
        fields = (line.split() for line in maps)
        return {os.path.realpath(f[5]) for f in fields if len(f) >= 6 and ".so" in f[5]}


def library_path(platlib: str, codec_dir: str) -> str:
    """LD_LIBRARY_PATH for ldd: torchcodec's, torch's and the NVIDIA wheels' library directories.

    torchcodec loads its core library by path before custom_ops, which names it by soname, so
    its own directory stands in for that preload.
    """
    nvidia = glob.glob(os.path.join(platlib, "nvidia", "*", "lib"))
    dirs = [codec_dir, os.path.join(platlib, "torch", "lib"), *nvidia]
    return ":".join([*dirs, os.environ.get("LD_LIBRARY_PATH", "")])


def check_libraries() -> None:
    """Refuse CUDA 13 sonames anywhere, and unresolved dependencies in loaded libraries."""
    import torchcodec

    platlib = sysconfig.get_path("platlib")
    # The directory of the torchcodec that was imported, not whichever copy metadata names.
    codec_dir = os.path.dirname(os.path.realpath(torchcodec.__file__))
    pattern = os.path.join(codec_dir, "**", "*.so*")
    libs = sorted(glob.glob(pattern, recursive=True))
    if not libs:
        fail("no torchcodec shared libraries found")
    loaded = loaded_libraries()
    if not any(os.path.realpath(lib) in loaded and "core" in os.path.basename(lib) for lib in libs):
        fail("importing torchcodec loaded none of its core libraries")
    env = dict(os.environ, LD_LIBRARY_PATH=library_path(platlib, codec_dir))
    for lib in libs:
        is_loaded = os.path.realpath(lib) in loaded
        # ldd names every dependency, found or not, so a CUDA 13 soname is caught either way.
        ldd = subprocess.run(["ldd", lib], capture_output=True, text=True, env=env, check=True)
        state = "loaded" if is_loaded else "not loaded"
        print(f"check_cuda12: ldd {os.path.relpath(lib, platlib)} ({state})")
        for raw in ldd.stdout.splitlines():
            line = raw.strip()
            name = line.split()[0] if line else ""
            if CUDA_LIB.search(line):
                print(f"  {line}")
            if any(m.group(2) == "13" for m in CUDA_LIB.finditer(line)):
                fail(f"{lib} resolves a CUDA 13 library: {line}")
            if is_loaded and "not found" in line and name not in DRIVER_LIBS:
                fail(f"{lib} has an unresolved dependency: {line}")


def main() -> None:
    """Run every check; any failure exits non-zero."""
    check_versions()
    check_imports()
    check_libraries()
    print("check_cuda12: OK")


if __name__ == "__main__":
    main()
