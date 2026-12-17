# ADR-149 — Semafore-tested engine images: apps name an engine, not a digest

Status: proposed, 2026-12-17. Catalog, CLI resolution, starter, canary wiring and local CUDA
warning are built and tested locally. **No engine image has been built or published**, and no
smoke test has run on a GPU. `vllm@0.32-cu129` is `pending_build` and cannot be deployed yet.

## Context

On 2026-12-16 and 2026-12-17 two upstream images failed on our H100 workers in two different
ways:

- `vllm/vllm-openai:v0.35.0` is built for CUDA 13.2, and our workers' driver supports 12.9
  (ADR-145, ADR-148).
- `vllm/vllm-openai:v0.32.0-cu129`, the CUDA 12.9 build that should have replaced it, ships a
  `torchcodec` built for CUDA 13. Its import fails with `libnvrtc.so.13` missing, and vLLM exits
  at start-up.

A customer who picks a raw digest owns both problems. Modal and Baseten avoid this by offering
images they have already tested on their fleet.

## Decision

1. **A catalog in the CLI.** `pkg/engines/catalog.json` is embedded in `sema-app` with each
   upstream image's registry documents (`pkg/engines/proofs/`). Each entry records:
   - a name, `<engine>@<major.minor>-cu<NN>`;
   - the engine version;
   - the CUDA it is built for;
   - its GPU types;
   - the upstream digest and tag;
   - the fixes applied and the build context for them;
   - the image apps run and its proof;
   - a status (`proven`, `published`, `pending_build`);
   - for a proven entry, the evidence.
2. **Verified when loaded, refused when inconsistent.** `engines.Load` runs in every CLI command
   that reads the catalog. The Dockerfile rules run in `go test ./pkg/engines`, because the
   build contexts are not embedded. Together they check all of these:
   - each proof resolves its pinned digest (`ImageProof.Resolve`: index, manifest and config
     digests);
   - the image config declares the entry's CUDA;
   - an entry without fixes runs its upstream digest;
   - an entry with fixes runs a different image built from `infra/engines/<slug>/Dockerfile`:
     its verified config is labelled with the entry and its upstream digest, and its layers start
     with every upstream layer;
   - that Dockerfile's only `FROM` is the upstream digest, and it names each fix;
   - the Dockerfile fetches nothing except a wheel installed with `--require-hashes` and
     `--no-deps` from `https://download.pytorch.org/whl/`, in the same instruction. There is no
     `curl`, `wget`, `apt-get install`, `ADD` of a URL or unpinned `pip install`;
   - a `pending_build` entry has no image and cannot resolve.
3. **Today's entries.**
   - `vllm@0.10-cu128`: `v0.10.2-x86_64` (CUDA 12.8). This is the image the M0 campaign served
     on H100 with driver 575 (2026-12-14), so it is `proven` and the starter's default.
   - `vllm@0.35-cu13`: `v0.35.0` (CUDA 13.2). It is `published`: no fix needed, but it needs
     R580+ workers (ADR-148) and its GPU smoke test.
   - `vllm@0.32-cu129`: `v0.32.0-cu129` with **torchcodec-cu129**. It is `pending_build`. vLLM
     publishes no `v0.35` CUDA 12.9 build (Docker Hub, read 2026-12-17), so this is the newest
     vLLM for CUDA 12.9 workers.
   - SGLang is not added. It needs the same smoke run before it is worth an entry.
4. **Resolved on the client, before upload.**
   - `app.json` may say `"engine": "vllm@0.35-cu13"` instead of `image`.
   - `sema-app validate`, `deploy`, `app run` and the artifact commands replace it with the
     engine's image and send the engine's proof.
   - The API receives an ordinary digest-pinned spec. Older servers need no change, and the
     server's CUDA preflight (ADR-145) and routing (ADR-148) see the real image.
   - `deploy` keeps `engine` in `app.json` when it pins weights.
   - A Dockerfile beside an engine is refused unless `--no-build` is passed.
   - An `image` that differs from the engine's is refused.
5. **Starter and canary.**
   - `sema-app init --template llm` writes `"engine": "vllm@0.10-cu128"`.
   - The release canary's `gpu-8b` reference app names the same engine. Its config refuses an
     engine that is not published, is not tested on the app's GPU, or is deployed by the
     published CLI (which may predate engines).
6. **Warn before upload.**
   - `GET /v1/orgs/{org}/capabilities` now reports `gpu_placements`: each placement's driver
     fact, as the preflight uses it.
   - `sema-app deploy` reads it and runs the same `CheckImageCUDA` locally, before weights are
     uploaded. It prints a warning that names the catalog engine that runs on the fleet.
   - Deploy also warns when `image` is the raw upstream digest of an engine that needs fixes
     (`v0.32.0-cu129`), because that image passes the CUDA check and still fails at start.
   - Suggestions prefer a `proven` engine tested on the fleet's GPU types, and `engine` is
     refused on a GPU type the entry was not tested on.
   - The API's refusal names that engine too. The previous message suggested a
     `v0.35.0-cu129` tag that does not exist.
   - A server that reports nothing leaves the warning off.
7. **Where fixed images live.** A fix layer is built with `sema-app image build` and published
   with `sema-app image publish`, which writes the proof the catalog embeds. It goes to a
   Semafore-owned **public** repository, not into the per-organization platform registry.
   ADR-112 mirroring copies it into each placement's registry by digest, as it does for
   `docker.io` images. This departs from the brief, which suggested the platform registry,
   because:
   - the platform registry's ownership check (`appregistry.CheckOwner`) is a tenant-isolation
     boundary, and an exception for engine paths would weaken it;
   - one digest must work in every environment, and each environment has its own platform
     registry.

## The prod-proven torchcodec fix (another session, ADR-146)

On 2026-12-17 a separate session (branch `claude/vllm-cu129-image-31d0c0`, commit `4a979c0`,
its own ADR-146) built `v0.32.0-cu129` with `torchcodec 0.16.0+cu129`. It is installed from
PyTorch's cu129 index, hash-pinned and `--no-deps`. The image is serving one organization's app
in prod (`…/reality-quest-vision@sha256:893ad97e…`). This is a better fix than removing
`torchcodec`, because video decoding keeps working.

That session then committed the fix in the catalog's layout (commit `feb572c`). This branch takes
its files unchanged: `infra/engines/vllm-0.32-cu129/` (Dockerfile, hash-pinned requirements,
build-time check) and `infra/engines/{codebuild.py,buildspec.yml,README.md}`. The Dockerfile
builds `FROM` the index digest and carries the engine labels. The catalog's fix is now
`torchcodec-cu129`. What remains:

- create the Semafore public repository (needs approval), because the prod image lives in one
  organization's app repository, which the tenant check refuses to every other organization;
- build there with `python3 infra/engines/codebuild.py vllm-0.32-cu129 --repository <public
  repo> --tag …`. The CodeBuild role's policy must allow that repository;
- publish its proof into `pkg/engines/proofs/`, set the image and mark the entry `published`.
  Its prod run is evidence toward `proven`.

## Smoke test

`infra/engines/engine_smoke.py` has two modes:

- `command` prints the exact `docker run` for an engine's published image, with the catalog's
  smoke model (`Qwen/Qwen2.5-0.5B-Instruct` at commit `7ae5576…`) mounted read-only.
- `check` probes `/health` and one 8-token completion and prints a JSON report.

An entry moves to `proven` only after the check passes on the platform's own GPU workers, and its
`evidence` names the report.

## Building `vllm@0.32-cu129` (needs approval; not run)

The image is several GB. Build it on a remote builder, never on a laptop with little disk:

```bash
# In CodeBuild (project semafore-engine-images; it builds only committed files). REPO is the
# Semafore public repository, for example public.ecr.aws/<alias>/semafore-engines/vllm.
python3 infra/engines/codebuild.py vllm-0.32-cu129 --repository "$REPO" --tag 0.32-cu129-20261217
# Verify the pushed digest and write the proof the catalog embeds (no push):
sema-app image publish --image "$REPO@sha256:<digest the build reports>" \
  --proof-out pkg/engines/proofs/semafore-vllm-0.32-cu129.image-proof.json
# Then set image, proof and status "published" in catalog.json; go test ./pkg/engines checks it.
```

Expected cost: build about 20 min on a `c6i.2xlarge`-class host (about $0.15), and about 10 GB
in the public repository (inside ECR Public's free storage). Creating the public repository is
a one-time step that needs approval. The GPU smoke test is one H100 for about 30 min (at most
about $2.25), or the stage canary run (at most $8).

## Not covered

- The catalog changes with the CLI, so a fixed entry reaches a project with the next CLI
  release. A server-side catalog would let the API resolve engines too. It is not needed while
  resolution is client-side.
- The CUDA warning does not stop the deploy, so weights are still uploaded before the API
  refuses.
- `sema-app validate` stays offline. Only `deploy` checks the fleet's drivers, because only it
  talks to the API.
- Engines are vLLM only. The catalog's schema is engine-agnostic.
