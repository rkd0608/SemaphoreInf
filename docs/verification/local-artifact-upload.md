# Local resumable artifact upload

Later contract update (2026-12-10 ET): the bundle cap is now 32 GiB. The evidence
below used the historical 8 GiB cap; it does not prove full-size delivery. See
[the updated bounds and verification](artifact-limit-20261210.md).

The loopback organization API and local rollout worker can share a private operator-owned
directory. Start the API with `--local-organizations --artifact-root "$store"` and give the worker
the same `--artifact-root`. Use the existing loopback organization credentials and an app spec
with an [artifact manifest](local-artifact-bundles.md).

```sh
sema-app artifact upload --org "$org" --spec "$spec" --source "$inputs"
sema-app artifact status --org "$org" --app "$app" --artifact "$artifact_id"
sema-app deployment stage --org "$org" --spec "$spec" --artifact "$artifact_id" \
  --image-proof "$proof" --idempotency-key "$request_id"
```

`app deploy` accepts the same `--artifact` option for initial deployment. Keep the exact manifest
in the spec. Reuse checks that the ID equals its canonical manifest digest and that the complete
bundle verifies inside the authenticated organization and app. The existing revision binds the
manifest through the canonical spec digest alongside the image identity and secret version
references. Earlier offline-prepared bundles remain usable.

Repeat the same upload command after an interruption. The API returns the saved offsets in
canonical file order, so the CLI reads and sends only the remaining bytes. The local API accepts
chunks up to 1 MiB and uses the existing manifest limit of 256 files and 8 GiB. Incomplete files
stay outside the worker's published path. Completion verifies each size and SHA-256 and
atomically exposes the marker and payload. If a file fails its digest check, supply the matching
bytes and rerun the upload. Changing the manifest changes the artifact ID.

## Verification, 2026-11-12

The CLI integration test used a loopback HTTP server, PostgreSQL 17, and a private filesystem
store. It dropped the response after committing a 1 MiB chunk. The CLI reported the committed
offset and resumed, refused a stale offset and wrong same-size content, and completed after
correction. A foreign identity could not inspect the upload. The local worker verification path
refused the incomplete bundle and resolved the published bytes. Initial deployment refused
incomplete and mismatched bundles. Initial deployment and staged reuse accepted the verified
artifact, and the staged revision retained the exact manifest digest.
[Integration test](../../cmd/sema-app/artifacts_test.go)

Three focused race runs and the full PostgreSQL-backed Go race suite passed. Go vet and module
verification passed. The wrapper stopped PostgreSQL and removed its temporary directory. The
[earlier Docker proof](local-artifact-bundles.md) verifies read-only mounting and historical rollback
of offline-prepared bundles. Hosted object storage and short-lived object credentials remain open,
along with hosted preparation before GPU allocation.
