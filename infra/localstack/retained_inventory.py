"""Independent read-only provider inventory for one frozen run and Region."""

import hashlib
import json
import re
import time
from datetime import UTC, datetime
from pathlib import Path

from retained_details import collect_declared_aws

# Native compute listings complement tagging discovery, which is not an
# authoritative existence check and omits untagged/unsupported resource types.
EC2 = {
    "instances": ("describe-instances", "Reservations"),
    "volumes": ("describe-volumes", "Volumes"),
    "snapshots": ("describe-snapshots", "Snapshots"),
    "addresses": ("describe-addresses", "Addresses"),
    "nat_gateways": ("describe-nat-gateways", "NatGateways"),
    "vpc_endpoints": ("describe-vpc-endpoints", "VpcEndpoints"),
}


def collect_inventory(runner, directory, *, nebius_cli=None):
    """Save whole provider pages, then summarize only the explicitly searched scope."""
    directory.mkdir(mode=0o700)
    inputs = runner.inputs
    deadline = min(getattr(runner, "deadline", float("inf")), time.monotonic() + 300)

    def remaining():
        left = deadline - time.monotonic()
        if left <= 0:
            raise TimeoutError("Retained inventory exhausted its closeout window")
        return min(30, left)

    report = {
        "schema_version": 1,
        "run_id": runner.run_id,
        "account_id": inputs["account_id"],
        "region": runner.region,
        "started_at": datetime.now(UTC).isoformat(),
        "source": "provider APIs, independent of platform allocation ledger",
        "categories": {},
        "raw_sha256": {},
        "errors": [],
        "coverage_gaps": [
            "Other accounts and Regions are outside this run-scoped inventory",
            "Tag discovery does not prove absence of untagged or unsupported resource types",
            "Object versions, registry contents, IAM objects and invoices are not enumerated",
        ],
        "full_retained_inventory_verified": False,
    }

    def save(label, value):
        raw = (json.dumps(value, indent=2) + "\n").encode()
        with (directory / (label + ".json")).open("xb") as handle:
            handle.write(raw)
        report["raw_sha256"][label + ".json"] = hashlib.sha256(raw).hexdigest()

    def finish():
        report["searched_categories_complete"] = not report["errors"]
        report["completed_at"] = datetime.now(UTC).isoformat()
        with (directory / "inventory.json").open("x") as handle:
            json.dump(report, handle, indent=2)
            handle.write("\n")
        return report

    try:
        identity = json.loads(runner.aws("sts", "get-caller-identity", timeout=remaining()))
        save("identity", identity)
        if identity.get("Account") != inputs["account_id"]:
            raise ValueError("Inventory caller differs from frozen account")
    except Exception as error:
        report["errors"].append({"category": "identity", "error": str(error)})
        return finish()

    for category, operation, key in (
        ("tag_discovery", "get-resources", "ResourceTagMappingList"),
        *((category, *spec) for category, spec in EC2.items()),
    ):
        records, seen, token = [], set(), ""
        try:
            for page in range(10000):
                if category == "tag_discovery":
                    args = [
                        "resourcegroupstaggingapi",
                        operation,
                        "--tag-filters",
                        json.dumps([{"Key": "semaphore:run", "Values": [runner.run_id]}]),
                    ]
                    if token:
                        args += ["--pagination-token", token]
                    token_key = "PaginationToken"
                else:
                    args = [
                        "ec2",
                        operation,
                        "--filter" if category == "nat_gateways" else "--filters",
                        f"Name=tag:semaphore:run,Values={runner.run_id}",
                    ]
                    if category == "snapshots":
                        args += ["--owner-ids", "self"]
                    if token:
                        args += ["--next-token", token]
                    token_key = "NextToken"
                data = json.loads(runner.aws(*args, "--no-paginate", timeout=remaining()))
                save(f"{category}-{page}", data)
                if not isinstance(data.get(key), list):
                    raise ValueError("Provider inventory omitted its result collection")
                records.extend(data[key])
                token = data.get(token_key)
                if not token:
                    break
                if not isinstance(token, str) or token in seen:
                    raise ValueError("Provider pagination token repeated or malformed")
                seen.add(token)
            else:
                raise ValueError("Provider pagination exceeded the bounded page limit")
            report["categories"][category] = {"pages_complete": True, "records": records}
        except Exception as error:
            report["categories"][category] = {"pages_complete": False, "records": records}
            report["errors"].append({"category": category, "error": str(error)})
            # An API error is evidence. In particular do not retry authentication
            # in another Region or overrule it with a successful different API.
            break

    if not report["errors"]:
        categories, errors, gaps = collect_declared_aws(runner, save, remaining)
        report["categories"].update(categories)
        report["errors"].extend(errors)
        report["coverage_gaps"].extend(gaps)

    if inputs.get("nebius") and not report["errors"]:
        if nebius_cli is None:
            from staging_nebius import nebius_cli
        project = inputs["nebius"]["project"]
        report["nebius_project"] = project
        for kind in ("instance", "disk"):
            category = "nebius_" + kind
            try:
                data = nebius_cli(
                    "compute", kind, "list", "--parent-id", project, "--all", timeout=remaining()
                )
                save(category, data)
                if data.get("next_page_token") or not isinstance(data.get("items"), list):
                    raise ValueError("Nebius --all returned incomplete inventory")
                owned = []
                for item in data["items"]:
                    cluster = (item.get("metadata", {}).get("labels") or {}).get(
                        "semaphore-cluster", ""
                    )
                    if cluster == runner.run_id or cluster.startswith(runner.run_id + "-"):
                        owned.append(item)
                report["categories"][category] = {"pages_complete": True, "records": owned}
                if kind == "instance":
                    controls = (
                        getattr(runner, "plan", {})
                        .get("plan28_dispatch", {})
                        .get("raw_controls", {})
                    )
                    matched = {}
                    for name, control in controls.items():
                        items = [
                            item
                            for item in data["items"]
                            if item.get("metadata", {}).get("id") == control["resource_id"]
                        ]
                        if len(items) != 1:
                            raise ValueError(
                                f"Pinned raw control {name} absent or ambiguous in project"
                            )
                        matched[name] = items[0]
                    if controls:
                        report["categories"]["raw_controls"] = {
                            "pages_complete": True,
                            "records": matched,
                        }
            except Exception as error:
                report["errors"].append({"category": category, "error": str(error)})
                break
        report["coverage_gaps"].append(
            "Nebius compute instances/disks only; IAM, buckets and networking remain separate"
        )
    return finish()


def inventory_receipt(plan, result, directory):
    """Rehash independent raw pages when closeout imports a retained inventory."""
    expected = result.get("teardown", {}).get("provider_inventory")
    if not isinstance(expected, dict):
        return "blocked: independent retained inventory required"
    root = Path(directory).resolve()
    folder = (root / "retained-inventory").resolve()
    if not folder.is_relative_to(root):
        raise ValueError("Retained inventory escapes its work directory")
    path = (folder / "inventory.json").resolve()
    if not path.is_relative_to(folder):
        raise ValueError("Retained inventory receipt escapes its directory")
    raw = path.read_bytes()
    observed = json.loads(raw)
    if observed != expected or any(
        observed.get(key) != plan["inputs"][key] for key in ("run_id", "account_id", "region")
    ):
        raise ValueError("Retained inventory differs from the native result or frozen scope")
    hashes = observed.get("raw_sha256")
    if not isinstance(hashes, dict) or not hashes:
        raise ValueError("Retained inventory lacks original provider pages")
    for name, digest in hashes.items():
        if not re.fullmatch(r"[a-z_]+(?:-[0-9]+)?\.json", name):
            raise ValueError("Unsafe inventory page name")
        page = (folder / name).resolve()
        if (
            not page.is_relative_to(folder)
            or hashlib.sha256(page.read_bytes()).hexdigest() != digest
        ):
            raise ValueError("Retained inventory raw page changed or escaped its directory")
    return {
        "status": "scoped-complete"
        if observed.get("searched_categories_complete") is True
        else "partial",
        "receipt_sha256": hashlib.sha256(raw).hexdigest(),
        "raw_sha256": hashes,
        "scope": {key: observed[key] for key in ("run_id", "account_id", "region")},
        "errors": observed.get("errors"),
        "coverage_gaps": observed.get("coverage_gaps"),
        "full_retained_inventory_verified": False,
    }
