# Plan 28 Phase 2b source comparison

2026-11-30 ET. The frozen Phase 2b plans and successful receipts for both serving-check
modes agree with the historical source commit `5becb82e4a95d36bcd521f835be7d6080c813f6b`.
Each plan's canonical digest matches its completed receipt. Each receipt contains the
three completed workloads `bench-llm`, `bench-recycle` and `bench-llm-recycle`.

| Input verification | Per arm |
| --- | ---: |
| Build-provenance files whose SHA-256 matches the historical Git blob | 286 |
| Other frozen input files whose SHA-256 matches the historical Git blob | 116 |
| Frozen files outside Git whose SHA-256 matches the archived local copy | 4 |
| Release artifacts whose SHA-256 matches the retained packet bytes | 41 |

The archived files are the bake result, preflight receipt, AWS freeze configuration and
the arm's Nebius template. The release manifest, including the CLI and Linux binary
digests, matches both plans. The checks used the recorded inputs and retained artifact
bytes. They did not rebuild the binaries.

At published commit `c51ef04a195c502ea5daa55bfe9704bf65209ace`, 65 of the historical
build-provenance files and five of the other Git-pinned inputs had changed. The complete
tracked delta covers **278 paths**, including additions. Its index in the machine-readable
record contains full Git object IDs and modes from both revisions. Reproduce it with:

```sh
git diff --raw --no-renames --no-abbrev --no-ext-diff 5becb82 c51ef04
git diff --no-ext-diff 5becb82 c51ef04
```

Use the historical source pin for the next freeze. Refresh the other end of the comparison
against the exact campaign source revision and include the new artifact, topology and
runner pins in the review. The recorded snapshot predates the local campaign dispatcher.

[Phase 2b results](bench-phase2b-20261128.md) and [verified inputs and delta index](plan28-phase2b-source-delta-20261130.json).
