"""Offline paid-validation index over existing runners; never launches infrastructure."""

import argparse
import hashlib
import json
from pathlib import Path


def build_index():
    """Keep prepared execution, prerequisite gates and manual proofs in one inventory."""
    from plan28_dispatch import CAMPAIGN_WINDOWS
    from staging_suite import M0_ROWS, ROWS
    from workloads import WORKLOADS

    groups = {}
    for name, workloads in M0_ROWS.items():
        groups[name] = {
            "runner": "infra/localstack/staging_suite.py",
            "selector": name,
            "workloads": workloads,
            "topology": "M0 frozen stack",
            "requires": [
                "fresh packet and built artifacts",
                "explicit paid approval",
                "keep stack",
                "D6 provider/per-service readback",
                "M0 timing",
                "current H100 bake",
            ],
            "evidence": [
                "native workload reports",
                "timing coverage",
                "usage and release",
                "D6 receipts",
            ],
        }
    groups["m0-voice"]["requires"].append("pinned voice fixture and GPU smoke")
    for name, phases in CAMPAIGN_WINDOWS.items():
        groups[f"p28-{name}"] = {
            "runner": "infra/localstack/staging_suite.py",
            "dispatch_window": name,
            "workloads": [w for names in phases.values() for w in names],
            "topology": "CPU EC2/TURN"
            if name.startswith("cpu-")
            else "frozen GPU comparison/capacity topology",
            "requires": [
                "exact plan28_dispatch schedule and budgets",
                "fresh packet and built artifacts",
                "explicit paid approval",
                "keep stack",
            ],
            "evidence": [
                "plan28 native closeout",
                "raw observations and source pins",
                "resource inventory",
            ],
        }
    groups["p28-cpu-product-load"]["requires"].extend(
        [
            "CLI with upload --report",
            "public import allowlist from the CPU product bootstrap",
        ]
    )
    groups["p28-cpu-product-load"]["evidence"].extend(
        [
            "five private-upload receipts and raw hashes",
            "public import observation",
            "revision/usage/useful-output joins",
        ]
    )
    groups["delivery-copy-reuse"] = {
        "runner": "infra/localstack/staging_suite.py",
        "selector": "pre-m0-copy-reuse",
        "workloads": ROWS["pre-m0-copy-reuse"],
        "topology": "CPU Nebius copy placement; separate from GPU-only M0",
        "requires": [
            "plan28_copy_reuse placement/lifecycle_timeout_s",
            "pinned companion source",
            "CPU fixture with artifacts",
            "explicit paid approval",
            "keep stack",
        ],
        "evidence": [
            "distinct allocations",
            "confirmed intermediate release",
            "identical copy record",
            "verified revision/image",
            "two metered replies",
        ],
    }
    groups["remote-build"] = {
        "runner": "infra/localstack/staging_suite.py",
        "selector": "pre-m0-remote-builds",
        "workloads": ROWS["pre-m0-remote-builds"],
        "topology": "existing paid CPU stack plus bounded disposable CPU build pool",
        "requires": [
            "plan29_remote_build exact service/AMI/base/probe pins and four-attempt budget",
            "plan29_build_ami_manifest pinned to service and exact local recipe; private "
            "image/snapshot readback",
            "baked guest AMI and independently restricted build network",
            "persistent private source storage and configured automatic build service",
            "bounded trusted weight-preparation scratch and pinned CPU weight fixture",
            "separate supervisor process credentials and authenticated private transfer listener",
            "fresh explicit paid approval covering build workers and failure injection",
            "keep stack; explicit build-pool teardown and all-page cleanup review",
        ],
        "evidence": [
            "Docker-free CLI source/job/image/revision/useful-output/usage joins",
            "uploaded weight manifest and server-owned verified preparation in the same operation",
            "disconnect recovery without a duplicate build",
            "metadata/private egress denial inside the actual build",
            "failed/cancelled/lost-worker terminal operations and positive cleanup",
            "scoped paginated provider inventory and raw logs",
            "independent review of local cross-tenant/corrupt-export refusals",
        ],
    }
    groups["remote-build-gpu"] = {
        "runner": "infra/localstack/staging_suite.py",
        "selector": "pre-m0-remote-build-gpu",
        "workloads": ROWS["pre-m0-remote-build-gpu"],
        "topology": "same private CPU build pool plus one frozen real GPU model worker",
        "requires": [
            "reviewed passing remote-build CPU fault/cleanup row for the same image and "
            "configuration",
            "plan29_remote_build_gpu public base, fixture spec and model manifest hashes",
            "verified R7 model bundle and existing real-device preflight for exact "
            "GPU/profile/agent/image",
            "all remote-build service/AMI/network/storage prerequisites",
            "fresh explicit approval for one additional build plus GPU boot/load/release "
            "budget; keep stack",
        ],
        "evidence": [
            "Docker-free source/weight/operation/image/revision joins and disconnect recovery",
            "real GPU profile/device/catalog sample, 128 generated model events and matched "
            "session usage",
            "positive build cleanup and serving-worker release",
            "raw report, build log and all-page inventory; independent qualification review",
        ],
    }
    for group in groups.values():
        if set(group["workloads"]) - WORKLOADS.keys():
            raise ValueError("Paid validation index contains an unregistered workload")
        group["execution_status"] = "not_run"
        group["qualification_status"] = "unverified"
    gates = {
        "p25-d4-hosted": [
            "matching local admission evidence index",
            "frozen wakeup setting",
            "hosted wait/renewal/readback evidence; local passes are not hosted proof",
        ],
        "p27-private-worker": [
            "fresh authenticated IAM/network inventory",
            "approved exact grant/egress delta",
            "hosted no-public-IP/no-ingress observation",
            "allowed/denied egress and stale epoch probes",
        ],
        "costs-and-inventory": [
            "complete scoped resource lifetimes",
            "successful session-minutes",
            "billing reconciliation",
        ],
        "sdk-and-media": [
            "SDK hosted/RDS/WebRTC/provider rows 3-16 in PAID_RUN_BACKLOG.md",
            "separate pinned model/API inputs and explicit approvals",
            "browser/microphone checks where needed",
        ],
        "release-and-build": [
            "remote-build native row plus image-bake/network/source-storage prerequisites",
            "remote-build-gpu native row; CPU execution never qualifies real-model GPU delivery",
            "pilot developer journey and independent tester gates",
        ],
    }
    return {
        "schema_version": 1,
        "launch_ready": False,
        "paid_run_started": False,
        "scope": "execution index only; prerequisites and raw-evidence review remain mandatory",
        "held_preparation": {
            "remote-build-ami": {
                "runner": "infra/validation/remote_build_prepare.py",
                "mode": "offline preparation only; no launch command",
                "execution_status": "not_run",
                "qualification_status": "unverified",
                "requires": [
                    "six pinned Linux amd64 binaries",
                    "reviewed base AMI/kernel/package pins and public network/key inputs",
                    "exact paid bake approval, registered owner/deadline and cleanup review "
                    "before Packer build",
                ],
                "followed_by": ["remote-build", "remote-build-gpu"],
            }
        },
        "groups": groups,
        "gated_validation": {
            k: {"status": "blocked_on_prerequisites", "requires": v} for k, v in gates.items()
        },
        "remaining_unbuilt_or_deferred": [
            "D1 admission function/A5 grant admission",
            "D5 table tuning/retention",
            "checkpoint go/no-go",
            "capacity fallback",
            "full warm-hit/cost curves",
            "complete invoice collection",
        ],
        "backlog": "docs/context/PAID_RUN_BACKLOG.md",
    }


def join_result(index, name, path):
    """Record native execution without promoting it to hosted qualification."""
    group = index["groups"][name]
    raw = Path(path).read_bytes()
    result = json.loads(raw)
    if (
        result.get("workloads_requested") != group["workloads"]
        or not result.get("run_id")
        or not result.get("plan_sha256")
    ):
        raise ValueError("Native result selection/run/plan identity differs from the indexed group")
    rows = result.get("workloads") or {}
    complete = result.get("status") == "complete" and all(
        rows.get(w, {}).get("status") == "complete" for w in group["workloads"]
    )
    group.update(
        execution_status="executed_pending_evidence_review" if complete else "incomplete",
        result_sha256=hashlib.sha256(raw).hexdigest(),
        run_id=result["run_id"],
        plan_sha256=result["plan_sha256"],
        native_outcomes={w: rows.get(w, {}).get("status", "missing") for w in group["workloads"]},
    )


def main():
    """Write an offline index, optionally joining exact native result selections."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument(
        "--result", nargs=2, action="append", default=[], metavar=("GROUP", "RESULT_JSON")
    )
    args = parser.parse_args()
    index = build_index()
    seen = set()
    for name, path in args.result:
        if name in seen or name not in index["groups"]:
            parser.error("result groups must be known and unique")
        seen.add(name)
        join_result(index, name, path)
    args.out.write_text(json.dumps(index, indent=2) + "\n")


if __name__ == "__main__":
    main()
