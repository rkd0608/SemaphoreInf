"""Record Plan 28 delivery evidence at the boundary each fixture exercises."""

import hashlib

from plan28_load import go_terminal_actions

PREPARED_TEST = "TestPgHostedArtifactUploadOnMinIO"
PUBLIC_IMPORT_TEST = "TestPublicImportObjectStoreRetryReuseAndPlacement"
PLACEMENT_TEST = "TestMinIOPlacementCopyReusesBlobsAndDeletes"

DELIVERY_CHECKS = {
    "pinned public import and private/local upload": (
        "Pinned public source and equivalent upload receipts with simulated source and object "
        "transports, durable job API with an injected publisher, and compiled CLI upload on MinIO",
        {
            "delivery-artifact.jsonl": (
                PUBLIC_IMPORT_TEST,
                "TestPublicImportObjectStoreCorruptionDoesNotPublish",
            ),
            "delivery-api.jsonl": ("TestPgPublicArtifactImportRoutesAndRunner",),
            "storage-probe.jsonl": ("TestMinIOVersionedArtifactPreparation",),
            "prepared-tests.jsonl": (PREPARED_TEST,),
        },
    ),
    "interruption and safe retry": (
        "Durable import lease and cancellation in PostgreSQL, retry after an interrupted "
        "simulated source, and compiled CLI resume from a committed MinIO chunk",
        {
            "delivery-directory.jsonl": ("TestPgArtifactImportDurableLeaseAndCancellation",),
            "delivery-artifact.jsonl": (PUBLIC_IMPORT_TEST,),
            "prepared-tests.jsonl": (PREPARED_TEST,),
        },
    ),
    "cold, unchanged and changed redeploy": (
        "Initial placement copy, identical copy with no new MinIO object versions, and changed "
        "file reuse; the full deploy timing cohorts remain open",
        {
            "delivery-artifact.jsonl": (
                PUBLIC_IMPORT_TEST,
                "TestUploadBlobReuseAcrossManifestsAndPublicImports",
                PLACEMENT_TEST,
            ),
        },
    ),
    "prepared placement content": (
        "Versioned MinIO copy and byte-verified download, PostgreSQL placement gating with "
        "a simulated provider, and a compiled Docker worker serving verified prepared content",
        {
            "delivery-artifact.jsonl": (PLACEMENT_TEST,),
            "delivery-directory.jsonl": (
                "TestPgFleetCopiesArtifactsBeforeTheFirstWorkerOnAPlacement",
            ),
            "prepared-tests.jsonl": (PREPARED_TEST,),
        },
    ),
    "invocation-to-useful timing": (
        "Requires one correlated trace from CLI invocation through first useful workload output",
        {},
    ),
}


def delivery_receipt(run, hashes):
    """Require exactly one pass for each claimed check, including optional MinIO tests."""
    evidence = {}
    rows = []
    for assertion, (scope, fixtures) in DELIVERY_CHECKS.items():
        actions = {}
        for name, names in fixtures.items():
            if name not in evidence:
                raw = (run / name).read_bytes()
                hashes[name] = hashlib.sha256(raw).hexdigest()
                evidence[name] = raw
            actions[name] = go_terminal_actions(evidence[name], names)
            if any(events != ["pass"] for events in actions[name].values()):
                raise ValueError(f"{name} is missing a required delivery test pass for {assertion}")
        rows.append(
            {
                "assertion": assertion,
                "scope": scope,
                "status": "passed" if fixtures else "blocked",
                "test_actions": actions,
            }
        )
    return rows
