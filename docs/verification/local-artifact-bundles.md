# Revision-bound artifacts on the local Docker worker

Later contract update (2026-12-10 ET): the bundle cap is now 32 GiB. The evidence
below used the historical 8 GiB cap; it does not prove full-size delivery. See
[the updated bounds and verification](artifact-limit-20261210.md).

For network upload, status and deployment reuse, see the [local artifact CLI](local-artifact-upload.md).

An organization deployment can declare a bundle in the app spec. For example, this manifest
declares a five-byte file containing `hello`.

```json
{
  "artifacts": {
    "mount_path": "/semaphore/artifacts",
    "files": [
      {
        "path": "weights/example.bin",
        "size": 5,
        "sha256": "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
      }
    ]
  }
}
```

The existing canonical spec digest binds the sorted file entries and the mount path. A revision
read returns the artifact manifest, and rollback copies it with the original image and secret
version references. The initial deploy and staged deployment require the exact OCI image proof
when the spec declares artifacts. The local worker accepts one bundle of up to 256 files and 8 GiB
at `/semaphore/artifacts` or a subdirectory. [Exact image proof](local-exact-image.md)

Prepare the bundle on the worker host under the operator account. Use an existing private directory
for the store and a separate input directory containing the files declared in the manifest.

```sh
sema-app prepare-artifacts --org "$org_id" --spec "$spec" \
  --source "$inputs" --artifact-root "$store"
```

Preparation runs offline and copies only declared regular files after checking their sizes and
SHA-256 hashes. It publishes a completion marker and the files together. Each organization and
app has its own directory under the operator-owned store. Keep a published bundle available for
as long as a serving or rollback revision references it.

Run the local rollout agent with `--local-rollout-app APP --slots 2 --base-port PORT` and
`--artifact-root "$store"`. Submit the manifest in `spec` and the registry documents in
`image_proof`. For replacements, `sema-app deployment stage` accepts `--image-proof FILE` with
the usual `--org`, `--spec`, and `--idempotency-key` flags.

The worker checks the prepared marker and every file before creating a container and again before
recycle. It derives the source directory from the claimed organization, app, and bundle digest.
Docker mounts only the payload directory as read-only with recursive bind mounts disabled. Before
starting the stopped container, the worker inspects the mount source, destination, and read-only
state. The operator store is part of the local trust boundary. [Docker bind mounts](https://docs.docker.com/engine/storage/bind-mounts/)

## Verification, 2026-11-12

The offline preparation CLI succeeded under a `077` host umask. Two race-enabled runs of the
real PostgreSQL and Linux amd64 Docker rollout used a non-root app process. Old and promoted
WebSockets read their respective bundle contents, rollback restored the historical bytes, and the
process received `EROFS` when it tried to create a directory inside the mount. A same-size
corruption was refused before Docker create while the active revision continued serving. Local
checks also covered an incomplete bundle, unlisted files, symlinks, cross-organization lookup,
and concurrent preparation of the same bundle.
[Integrated rollout](../../pkg/appapi/local_rollout_test.go) · [Artifact store tests](../../pkg/appartifact/local_test.go)

The full Go race suite and `go vet ./...` passed. The test wrapper confirmed PostgreSQL shutdown,
absence of the labelled Docker containers, and removal of the temporary fixture store.

The later [startup report proof](local-startup-reports.md) retained artifact and application failure
reports through cleanup. The [runtime secret proof](local-runtime-secrets.md) combined the exact
bundle with a pinned dummy secret. Hosted artifact transfer and workload-specific dependency and
import checks remain open.
