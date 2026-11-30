"""Record the product and security assertions exercised by the local rehearsal."""

import hashlib
import json
from pathlib import Path

from plan28_load import go_terminal_actions

PRODUCT_SCOPES = {
    "P28-PRODUCT": "CLI quickstart, Console runner, try keys, registry policy and app lifecycle",
    "P28-SEC": "Local secret envelope contract, worker link identity and epoch fencing",
}

# Each entry records the exact fixture and the scope of a successful observation.
PRODUCT_CHECKS = {
    "P28-PRODUCT": {
        "cli-quickstart": (
            "product-cli.jsonl",
            (
                "TestQuickstartCommandsAreAllCovered",
                "TestPgDockerQuickstartEndToEnd",
                "TestDeploySelectsPublicSourceWithoutLocalWeights",
            ),
            "Installed starter journey and import-job commands with fixture-owned state; "
            "public deploy source selection with simulated deploy steps",
        ),
        "console-test-runner": (
            "product-console.json",
            (),
            "Console runner with simulated WebSocket, HTTP stream and WebRTC responses",
        ),
        "try-key-lifecycle": (
            "product-api.jsonl",
            ("TestPgDevelopersMintAndRevokeOnlyShortTryAppKeys",),
            "Developer scope, TTL limit, expiry and creator-only revocation",
        ),
        "registry-ownership": (
            "product-api.jsonl",
            ("TestPgRegistryPushCredentialAndOwnership",),
            "Push authorization, repository boundary and credential response using a local issuer",
        ),
        "registry-storage-limit": (
            "product-api.jsonl",
            ("TestPgRegistryPushRefusedPastTheStorageCap",),
            "Push credential refusal, override and reset using simulated usage",
        ),
        "app-deletion": (
            "product-api.jsonl",
            ("TestPgOrgAppDeleteRouteAndRepositoryRemoval",),
            "Confirmed app retirement and repository removal through a local issuer",
        ),
        "organization-archive": (
            "product-archive.jsonl",
            ("TestPgOrganizationArchiveWaitsForConfirmedCleanup",),
            "Archive waits for allocations and repository cleanup",
        ),
        "name-reuse": (
            "product-api.jsonl",
            (
                "TestPgDeletedAppNameIsReusedAsANewIncarnation",
                "TestPgNameReuseWaitsForTheDeleteToComplete",
            ),
            "Replacement app gets a fresh incarnation and isolated history",
        ),
    },
    "P28-SEC": {
        "secret-envelope": (
            "product-api.jsonl",
            ("TestPgOrganizationSecretVersionsAreSealedThroughKMS",),
            "PostgreSQL and the API use a local KMS fixture",
        ),
        "foreign-context-refusal": (
            "product-security.jsonl",
            (
                "TestKMSSealerRefusesAnotherIdentity",
                "TestKMSSealerRefusesTamperingAndAnotherKey",
            ),
            "The local KMS fixture rejects foreign identity, tampered data and another key",
        ),
        "worker-link-identity": (
            "product-security.jsonl",
            (
                "TestGatewayRefusesDeadEpochs",
                "TestGatewayRefusesUntrustedOrNonWorkerPeers",
                "TestWorkerRefusesAGatewayWithoutTheGatewayIdentity",
                "TestEpochRotationMovesToANewLinkAndDrainsTheOld",
                "TestDiscoveredGatewaysFollowTheJoinedEpoch",
            ),
            "Loopback links verify mutual TLS identity, epoch rejection, rotation and discovery",
        ),
    },
}


def _console_passed(raw):
    report = json.loads(raw)
    rows = report["testResults"]
    if len(rows) != 1 or not Path(rows[0]["name"]).as_posix().endswith("/src/lib/tryApp.test.ts"):
        return False
    tests = rows[0]["assertionResults"]
    sections = {test["ancestorTitles"][0] for test in tests if test["ancestorTitles"]}
    return (
        report["success"] is True
        and bool(tests)
        and all(test["status"] == "passed" for test in tests)
        and {"runHttpStream", "runWebSocket", "parseWebRTCAdmission"} <= sections
    )


def product_receipt(run):
    """Bind each local verdict to its unskipped Go or Console test results."""
    sources = (run / "source-before.json").read_bytes()
    cleanup = (run / "product-cleanup.json").read_bytes()
    if not json.loads(sources) or json.loads(cleanup).get("clean") is not True:
        raise ValueError("Product rehearsal source or cleanup evidence is missing")
    hashes = {
        "source-before.json": hashlib.sha256(sources).hexdigest(),
        "product-cleanup.json": hashlib.sha256(cleanup).hexdigest(),
    }
    cases = {}
    for case_id, checks in PRODUCT_CHECKS.items():
        cases[case_id] = []
        for check_id, (name, tests, scope) in checks.items():
            detail = {
                "id": check_id,
                "scope": scope,
                "required_tests": list(tests),
                "evidence": name,
            }
            try:
                raw = (run / name).read_bytes()
                hashes[name] = hashlib.sha256(raw).hexdigest()
                if tests:
                    actions = go_terminal_actions(raw, tests)
                    detail["test_actions"] = actions
                    status = (
                        "passed"
                        if all(events == ["pass"] for events in actions.values())
                        else "failed"
                        if any("fail" in events for events in actions.values())
                        else "blocked"
                    )
                else:
                    status = "passed" if _console_passed(raw) else "failed"
            except FileNotFoundError:
                status = "blocked"
            except (ValueError, KeyError, TypeError, AttributeError, IndexError):
                status = "failed"
            cases[case_id].append({**detail, "status": status})
    return {"directory": run.name, "sha256": hashes, "cases": cases}
