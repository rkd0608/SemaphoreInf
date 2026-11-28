# Plan 26 J3a: one `sema-app deploy`, local, 2026-11-28

Local build only. No hosted run, cloud or new authorization. It implements the CLI half of
[Plan 26](../plan/26-developer-journey.md) J3. The platform-run registry (J3b) and the
organization delete (J3c) are separate slices.

## What was built (`cmd/sema-app/deploy.go`)

`sema-app deploy`, run inside a project directory with no flags:

1. **Checks before any side effect.** It refuses, with what to do next, when there is:
   - no `app.json` ("create a project with `sema-app init NAME`, or cd into one");
   - no organization (`auth login` or `org use`);
   - an unpinned image with no registry to build to (`--registry` or `SEMA_REGISTRY`);
   - declared weights with no `./weights` directory (or `--weights DIR`).
2. **Image.** With a `Dockerfile` and a registry (`--registry HOST/NAMESPACE` or
   `SEMA_REGISTRY`), it builds with local BuildKit for `linux/amd64`, publishes, and pins the
   published digest into `app.json` like a lockfile, saving `image-proof.json` next to it. Without
   a registry it deploys the pinned image already in `app.json` and says how to build instead. The
   starter project deploys this way on its first try.
3. **Weights.** When `app.json` declares artifacts, it uploads `./weights` through the existing
   resumable, verified upload. The artifact ID is the manifest digest, so unchanged weights are
   reused rather than sent again.
4. **Deploy.** It sends the exact `app.json`, the image proof and the artifact ID to the
   organization app API.
5. **Wait.** It polls the runtime view every 2 s and prints each new replica phase (for example
   `starting: image_pull`) and each new failure once. It stops with the reason when placement is
   blocked. When the desired revision is active with a free slot it prints that the app is live,
   the session path (full URL when `SEMA_GATEWAY_URL` is set), and the next commands. **Ctrl-C and
   `--timeout` (default 15 m) leave the deployment running** and say how to check it.

Explicit `--org`, `--registry`, `--weights` and `--timeout` override the defaults. The existing
`image build/publish`, `artifact upload` and `app deploy --org` commands are unchanged and are
what deploy runs.

## Evidence

| Check | Result |
| --- | --- |
| 10 flow tests with fake steps: pinned image waits through phases to live (each phase printed once, app.json untouched); Dockerfile + registry builds, pins the digest in app.json and sends and saves the proof; Dockerfile without registry deploys the pinned image with guidance; declared weights uploaded and the artifact passed, missing `./weights` refused; refusals for no org, no project and unpinned-without-registry; placement block stops with its reason; a repeated failure printed once; timeout and Ctrl-C leave it running; API failure reported with no polling | pass |
| `TestPgDeployUploadsWeightsAndDeploysFromTheProject` against the real API and PostgreSQL 17.6 (throwaway local container): `sema-app deploy` with no flags uploaded a 2-chunk weight file, deployed the spec with its image proof and artifact, the revision bound the exact manifest digest, the 3 s wait ended with the deploy left running (no worker in this test), and a second deploy reused the upload and kept the same version | pass |
| `TestPgArtifactCLIResumesAndStagesVerifiedBundle` (existing) on the same database | pass |
| `go test -race ./cmd/sema-app` (full package) | pass, 125.8 s |

## Limits and open items

- **Reaching "live" was not observed against real workers.** The PostgreSQL test has no worker, so
  the ready path is covered by the flow tests only. The local stack rehearsal (J7) covers it end
  to end.
- **The registry is still the developer's** (`--registry`). J3b adds a registry the platform runs,
  with a short-lived push credential from the API, so no registry setup is needed.
- `docker buildx` output goes to stderr during a build. A failed build ends deploy with BuildKit's
  message.
- **No organization delete yet** (J3c).
