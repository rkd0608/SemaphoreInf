# Local artifact file store verification (cold-start lever, CORE-06 track)

On 2026-11-14 the per-organization artifact file store passed locally on macOS (Docker 29.5.3,
PostgreSQL 17.11, MinIO) on top of `744c860` with the uncommitted CORE-05e, CORE-03b and
cold-start ledger work in the tree. No cloud resource was used.

## What changed

- **Store.** Object preparation ([`PrepareFromObjectsReport`](../../pkg/appartifact/objects.go))
  now keeps each downloaded file under `<store>/<organization>/.blobs/<sha256>`
  ([`blobs.go`](../../pkg/appartifact/blobs.go)). A bundle file and its stored copy are hard
  links to the same read-only bytes. A later manifest of the same organization that names the
  same bytes links them instead of downloading. `.blobs` is not a valid app name.
- **Trust.** A stored copy is linked into the staged bundle and then hashed there. A copy
  that is not the declared read-only bytes is removed and downloaded again. Bundle
  verification on every start and recycle is unchanged, so a bundle that shares a corrupted
  copy is refused rather than served.
- **Isolation.** Files never cross organizations: each organization has its own store.
- **Resume.** Files completed before an interrupted preparation stay in the store, so a retry
  downloads only what is missing.
- **Report.** Preparation logs counts and bytes downloaded and reused. An existing bundle is
  only verified and reports nothing.

## Evidence

| Check | Result |
|---|---|
| Unit, against a fake versioned object server: second manifest with one changed file downloads one file; unchanged weights downloaded once; both bundles verify; reused file is one read-only inode | Pass |
| Another organization preparing the same manifest downloads everything | Pass |
| Corrupted stored copy: not reused, replaced by a fresh download, the new bundle verifies, the bundle sharing the corrupt copy is refused, the repaired copy is reused next | Pass |
| The test did not compile before the implementation | Fail as expected |
| Mutation: stored copy linked without verification | Caught |
| Mutation: one store shared by all organizations | Caught |
| `go test -race ./pkg/... ./cmd/...` with PostgreSQL, MinIO, Docker and compiled workers | Pass (job `core06-blobs-full-1`) |
| `golangci-lint run` on `pkg/appartifact` and `cmd/sema-app` | One unchecked close in the new file, fixed; older findings remain on untouched lines |

## Where it helps today, and where it does not

- **Helps now:** any host that prepares more than one manifest for an organization, such as
  the artifact preparation job that verifies each staged revision, and retries after an
  interrupted download.
- **Does not help yet:** a dedicated worker. Each prepared worker is one disposable VM for one
  revision, so its store starts empty and it downloads the whole bundle. The worker benefit
  needs the store to arrive with the VM, for example an organization cache volume or snapshot
  attached at launch. That is not designed or built.

## Not covered

- No download-time saving was measured; the test counts requests and bytes.
- Nothing removes stored files. A file no bundle links any more stays until the host is
  discarded.
- The local copy path (`Prepare` from a source directory) does not use the store.
- Downloads are still sequential, one file at a time.
- Hard links need the store on one filesystem, which the single store directory guarantees.
