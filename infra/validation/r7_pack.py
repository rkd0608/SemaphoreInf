"""Freeze R7 fixtures with small local weights; OCI layers are copied by the platform."""

import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
from pathlib import Path
from urllib.parse import quote

import httpx
import llm_fixture
from ec2_run import ROOT
from staging_boot import digest
from staging_pack import build_console, go_build, release_sources

MODELS = json.loads((ROOT / "apps/fixtures/r7-models.json").read_text())
BASE_KINDS = ("gpu_echo", "speaches", "http_llm")
PINNED_IMAGE = re.compile(r"[a-z0-9.-]+(?::[0-9]+)?/[a-z0-9._/-]+@sha256:[0-9a-f]{64}")
DEFAULT_MODEL_BYTES = 2 * 1024**3
# Plan 31 M0 voice: the Haru clip is the first seconds of the pinned synthesized speech, as WAV.
HARU_VOICE_SECONDS = 12
SPEECH = ROOT / "infra/validation/fixtures/s5_moshi_speech.pcm.gz"


def packed_kinds():
    """The fixtures this pack builds: Haru only once its image is built and digest-pinned."""
    haru = MODELS.get("haru")
    if haru and PINNED_IMAGE.fullmatch(haru.get("image") or ""):
        return (*BASE_KINDS, "haru")
    return BASE_KINDS


def write_voice(target, seconds=HARU_VOICE_SECONDS):
    """A mono PCM16 24 kHz WAV of the first seconds of the pinned speech (deterministic)."""
    import gzip
    import wave

    with gzip.open(SPEECH, "rb") as stream:
        pcm = stream.read(seconds * 24000 * 2)
    if len(pcm) != seconds * 24000 * 2:
        raise ValueError("pinned speech is shorter than the voice clip")
    with wave.open(str(target), "wb") as out:
        out.setnchannels(1)
        out.setsampwidth(2)
        out.setframerate(24000)
        out.writeframes(pcm)


def manifest(source):
    """Every regular bundle file, with its exact bytes, is in the app's artifact manifest."""
    return {
        "mount_path": "/semaphore/artifacts",
        "files": [
            {
                "path": str(p.relative_to(source)),
                "size": p.stat().st_size,
                "sha256": "sha256:" + digest(p),
            }
            for p in sorted(source.rglob("*"))
            if p.is_file()
        ],
    }


def fixture_specs(sources, gpu_type="L40S"):
    """Exact GPU specs for the three independent customer fixture protocols."""
    echo = json.loads((ROOT / "apps/examples/echo.json").read_text())
    common = {
        "gpu": {"type": gpu_type, "count": 1},
        "sessions_per_replica": 1,
        "session": {"idle_timeout_s": 120, "max_duration_s": 180},
        "scaling": {"min_warm": 1, "max_replicas": 1},
        "recycle": "restart_after_session",
        "placement": {"providers": ["nebius"], "gpu_types": [gpu_type]},
    }
    gpu = {
        **echo,
        **common,
        "name": "r7-gpu-echo",
        "image": "docker.io/library/" + echo["image"],
        "command": ["python", "-u", "-c", (ROOT / "apps/fixtures/gpu-echo/server.py").read_text()],
        "env": ["PORT=8765", "SESSION_GPU_MIB=1024"],
    }
    speech = {
        **common,
        "name": "r7-speaches",
        "image": MODELS["speaches"]["image"],
        "command": [
            "uvicorn",
            "--factory",
            "speaches.main:create_app",
            "--host",
            "0.0.0.0",
            "--port",
            "8000",
        ],
        "protocol": "websocket",
        "path": "/v1/realtime",
        "port": 8000,
        "health": {"path": "/health", "startup_timeout_s": 600},
        "env": [
            "HF_HOME=/semaphore/artifacts/hf",
            "HF_HUB_OFFLINE=1",
            "TRANSFORMERS_OFFLINE=1",
            "HF_HUB_ENABLE_HF_TRANSFER=0",
            "WHISPER__INFERENCE_DEVICE=cuda",
            "WHISPER__COMPUTE_TYPE=float16",
        ],
    }
    llm = {
        **common,
        "name": "r7-http-llm",
        "image": MODELS["http_llm"]["image"],
        "command": list(llm_fixture.COMMAND),
        "protocol": "http_stream",
        "path": "/v1/completions",
        "port": llm_fixture.SERVE_PORT,
        "health": {"path": "/health", "startup_timeout_s": 600},
        "env": list(llm_fixture.ENV),
    }
    specs = {"gpu_echo": gpu, "speaches": speech, "http_llm": llm}
    if "haru" in sources:
        specs["haru"] = haru_spec(common)
    for key, spec in specs.items():
        spec["artifacts"] = manifest(sources[key])
    return specs


def haru_spec(common):
    """Plan 31 M0 voice: Haru-4B full duplex on vLLM-Omni behind its session wrapper."""
    return {
        **common,
        "name": "m0-haru-voice",
        "image": MODELS["haru"]["image"],
        "command": ["/bin/sh", "/app/serve-haru.sh"],
        "protocol": "websocket",
        "path": "/session",
        "port": 8080,
        "health": {"path": "/health", "startup_timeout_s": 1800},
        "env": ["HARU_ARTIFACTS=/semaphore/artifacts"],
    }


def download_model(client, source, model):
    """Verify pinned revision file sizes and upstream blob hashes while streaming to disk."""
    repo, revision = model["model"], model["revision"]
    if not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise ValueError("pin an immutable Hugging Face revision")
    reply = client.get(f"https://huggingface.co/api/models/{repo}/revision/{revision}?blobs=true")
    reply.raise_for_status()
    info = reply.json()
    if info["sha"] != revision:
        raise ValueError("model revision changed")
    files = [f for f in info["siblings"] if f["rfilename"] != ".gitattributes"]
    # Each model has an explicit size bound (2 GiB unless pinned otherwise, as Haru's 12 GiB).
    # Never start unbounded downloads.
    bound = model.get("max_bytes", DEFAULT_MODEL_BYTES)
    expected = sum(f.get("size", (f.get("lfs") or {}).get("size", 0)) for f in files)
    if (
        expected <= 0
        or expected > bound
        or shutil.disk_usage(source.parent).free < expected + 2 * 1024**3
    ):
        raise ValueError("model pack exceeds its pinned storage bound or free space")
    observations = []
    for record in files:
        name = record["rfilename"]
        target = source / name
        if target.is_absolute() and not target.resolve().is_relative_to(source.resolve()):
            raise ValueError("model file escapes the bundle")
        target.parent.mkdir(parents=True, exist_ok=True)
        sha256, sha1 = hashlib.sha256(), hashlib.sha1()
        size = record.get("size", (record.get("lfs") or {}).get("size", 0))
        sha1.update(f"blob {size}\0".encode())
        count = 0
        with client.stream(
            "GET", f"https://huggingface.co/{repo}/resolve/{revision}/{quote(name, safe='/')}"
        ) as stream:
            stream.raise_for_status()
            with target.open("xb") as output:
                for chunk in stream.iter_bytes():
                    count += len(chunk)
                    if count > size:
                        raise ValueError("model download exceeds its pinned size")
                    output.write(chunk)
                    sha256.update(chunk)
                    sha1.update(chunk)
        lfs = record.get("lfs")
        if (
            count != size
            or (lfs and sha256.hexdigest() != lfs["sha256"])
            or (not lfs and sha1.hexdigest() != record["blobId"])
        ):
            raise ValueError("model file digest/size differs from the revision manifest")
        observations.append({"path": name, "size": count, "sha256": sha256.hexdigest()})
        print(f"Pinned {repo}@{revision[:12]} {name} ({count} bytes)", flush=True)
    return observations


def pack(base, output, *, gpu_type="L40S"):
    """Fresh packet; retain the CPU fixtures unchanged, rebuild every executable from source."""
    output.mkdir(mode=0o700)
    release = json.loads((base / "release.json").read_text())
    for name in release["artifacts"]:
        source, target = base / name, output / name
        if digest(source) != release["artifacts"][name]:
            raise ValueError("base packet drift")
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source, target)
    kinds = packed_kinds()
    for kind in kinds:
        (output / "bundles" / kind).mkdir(parents=True)
    (output / "bundles/gpu_echo/fixture.txt").write_text("R7 GPU echo artifact copy\n")
    if "haru" in kinds:
        write_voice(output / "bundles/haru/voice.wav")
    sources = {kind: output / "bundles" / kind for kind in kinds}
    weights = {}
    with httpx.Client(timeout=120, follow_redirects=True) as client:
        for kind, model in MODELS.items():
            if kind not in kinds:
                print(f"Skipping {kind}: its image is not built and digest-pinned yet", flush=True)
                continue
            if kind == "speaches":
                cache = sources[kind] / "hf/hub" / ("models--" + model["model"].replace("/", "--"))
                snapshot = cache / "snapshots" / model["revision"]
                snapshot.mkdir(parents=True)
                weights[kind] = download_model(client, snapshot, model)
                (cache / "refs").mkdir()
                (cache / "refs/main").write_text(model["revision"])
            else:
                model_dir = sources[kind] / "model"
                model_dir.mkdir()
                weights[kind] = download_model(client, model_dir, model)
    (output / "model-manifest.json").write_text(
        json.dumps({"models": MODELS, "files": weights}, indent=2) + "\n"
    )
    return finish_packet(output, release, sources, gpu_type=gpu_type)


def refresh(base, output, *, gpu_type="L40S", reuse_binaries=False):
    """Create a new candidate after a source fix, retaining verified model bytes unchanged."""
    release = json.loads((base / "release.json").read_text())
    if json.loads((base / "model-manifest.json").read_text())["models"] != MODELS:
        raise ValueError("reuse requires the same pinned model revisions and runtime images")
    if reuse_binaries and (
        not release.get("source_provenance")
        or any(
            digest(ROOT / path) != expected
            for path, expected in release["source_provenance"].items()
        )
    ):
        raise ValueError("executable reuse requires matching source provenance")
    output.mkdir(mode=0o700)
    for name, expected in release["artifacts"].items():
        source, target = base / name, output / name
        if digest(source) != expected:
            raise ValueError("candidate reuse has artifact drift")
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source, target)
        if reuse_binaries and name in ("sema-cli", "sema-linux", "r7-probe"):
            shutil.copymode(source, target)
    sources = {
        kind: output / "bundles" / kind
        for kind in packed_kinds()
        if (output / "bundles" / kind).is_dir()
    }
    return finish_packet(output, release, sources, gpu_type=gpu_type, reuse_binaries=reuse_binaries)


def finish_packet(output, release, sources, *, gpu_type, reuse_binaries=False):
    """Build executables last, validate specs, then freeze artifacts and source provenance."""
    host = {**os.environ, "GOOS": "", "GOARCH": "", "CGO_ENABLED": "0"}
    linux = {**host, "GOOS": "linux", "GOARCH": "amd64"}
    runtime_sources = release_sources()
    if reuse_binaries:
        previous = release.get("source_provenance", {})
        runtime_sources = {
            path: sha for path, sha in runtime_sources.items() if previous.get(path) == sha
        }
    else:

        def run(*args):
            subprocess.run(args, cwd=ROOT, check=True, timeout=240)

        build_console(run)
    builds = (
        ("sema-cli", "./cmd/sema-app", "", host),
        ("sema-linux", "./cmd/sema-app", "console", linux),
        ("r7-probe", "./apps/fixtures/r7-client", "", host),
    )
    for filename, package, tags, env in () if reuse_binaries else builds:
        target = output / filename
        target.unlink(missing_ok=True)
        subprocess.run(go_build(target, package, tags), cwd=ROOT, env=env, check=True, timeout=240)
    release["files"]["r7_probe"] = "r7-probe"
    gpu_profile = f"infra/worker-ami/gpu/{gpu_type.lower()}.json"
    shutil.copyfile(ROOT / gpu_profile, output / "gpu-profile.json")
    shutil.copyfile(
        ROOT / "infra/validation/fixtures/s5_moshi_speech.pcm.gz", output / "speech.pcm.gz"
    )
    for kind, spec in fixture_specs(sources, gpu_type).items():
        spec_name = kind + "-spec.json"
        (output / spec_name).write_text(json.dumps(spec, indent=2) + "\n")
        subprocess.run(
            [str(output / "sema-cli"), "validate", "--spec", str(output / spec_name)],
            check=True,
            timeout=30,
        )
        descriptor = kind + "-image.json"
        (output / descriptor).write_text(json.dumps({"image": spec["image"]}) + "\n")
        workload = kind + "-workload.json"
        (output / workload).write_text(json.dumps({"fixture": kind}) + "\n")
        release["fixtures"][kind] = {
            "remote_image": spec["image"],
            "image_descriptor": descriptor,
            "spec": spec_name,
            "workload": workload,
            "artifact_source": "bundles/" + kind,
        }
        if kind in MODELS:
            release["fixtures"][kind]["model_id"] = MODELS[kind]["model"]
    if not reuse_binaries and release_sources() != runtime_sources:
        raise ValueError("Common runtime source changed while packaging the GPU release")
    release["source_provenance"] = {
        **runtime_sources,
        **{
            str(p.relative_to(ROOT)): digest(p)
            for p in sorted((ROOT / "apps/fixtures/r7-client").rglob("*.go"))
            if not p.name.endswith("_test.go")
        },
    }
    release["source_provenance"].update(
        {
            name: digest(ROOT / name)
            for name in (
                "go.mod",
                "go.sum",
                "apps/fixtures/r7-models.json",
                "apps/fixtures/gpu-echo/server.py",
                *(
                    [
                        "apps/fixtures/haru-voice/Dockerfile",
                        "apps/fixtures/haru-voice/serve-haru.sh",
                        "apps/fixtures/haru-voice/session.py",
                        "infra/validation/fixtures/duplex_speech_60s.json",
                    ]
                    if "haru" in sources
                    else []
                ),
                gpu_profile,
            )
        }
    )
    release["artifacts"] = {
        str(p.relative_to(output)): digest(p) for p in sorted(output.rglob("*")) if p.is_file()
    }
    (output / "release.json").write_text(json.dumps(release, indent=2) + "\n")
    return release


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--reuse-models", action="store_true")
    parser.add_argument("--reuse-binaries", action="store_true")
    parser.add_argument("--gpu-type", choices=("L40S", "H100"), default="L40S")
    args = parser.parse_args()
    if args.reuse_models:
        refresh(
            args.base.resolve(),
            args.out.resolve(),
            gpu_type=args.gpu_type,
            reuse_binaries=args.reuse_binaries,
        )
    elif args.reuse_binaries:
        parser.error("--reuse-binaries requires --reuse-models")
    else:
        pack(args.base.resolve(), args.out.resolve(), gpu_type=args.gpu_type)
