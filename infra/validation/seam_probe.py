"""Read-only seam preflight: catch first-contact failure classes before any paid run.

Program A's free half (platform-robustness-audit-20261124.md). No VM is created; nothing
is billed. Checks:

- image_quota_headroom: regional tenant usage against the compute.image.count allowance
  (attempt 1's wall: limit 5, requested 6).
- control_url_reachable: the worker enrolls against ControlURL from the public internet;
  an unreachable or untrusted edge dies as never_ready with no platform-visible retry.
  The URL comes from the operator's catalog (SSM); pass it explicitly.

Missing observations fail closed: every check records pass/fail/unverified and the exit
code is nonzero unless every check passed.

Usage:
  python3 infra/validation/seam_probe.py \
      --project project-e00grpdppr00rfn67esey8 --tenant tenant-e00m5gz4brmqv4maec \
      --region eu-north1 [--control-url https://...] [--out seam-probe.json]

Use --image-quota-only before an image bake, when the staging control URL
does not exist yet.
"""

import argparse
import json
import ssl
import subprocess
import urllib.request
from pathlib import Path
from urllib.parse import urlparse

NEBIUS = "nebius"


def nebius_json(args):
    """Read JSON from the Nebius CLI within the preflight deadline."""
    done = subprocess.run(
        [
            NEBIUS,
            *args,
            "--format",
            "json",
            "--no-browser",
            "--auth-timeout",
            "5s",
            "--timeout",
            "12s",
            "--retries",
            "1",
        ],
        capture_output=True,
        text=True,
        timeout=20,
    )
    if done.returncode:
        raise RuntimeError(f"nebius {' '.join(args)}: {done.stderr.strip()[-200:]}")
    return json.loads(done.stdout)


def image_quota_headroom(tenant, region):
    """Require one free image slot in the regional tenant allowance."""
    out = {"check": "image_quota_headroom", "tenant": tenant, "region": region}
    try:
        allowance = nebius_json(
            [
                "quotas",
                "quota-allowance",
                "get-by-name",
                "--parent-id",
                tenant,
                "--name",
                "compute.image.count",
                "--region",
                region,
            ]
        )
        spec, status = allowance["spec"], allowance["status"]
        if spec["region"] != region or status["state"] != "STATE_ACTIVE":
            raise ValueError("regional image quota allowance is not active")
        limit = int(spec["limit"])
        # The API omits the zero usage field for unused allowances.
        usage = int(
            status.get("usage", 0)
            if status.get("usage_state") == "USAGE_STATE_NOT_USED"
            else status["usage"]
        )
        if limit < 0 or usage < 0:
            raise ValueError("negative image quota or usage")
        out["tenant_limit"] = limit
        out["tenant_usage"] = usage
        out["result"] = "pass" if usage < limit else "fail"
        out["detail"] = f"{usage}/{limit} tenant images used in {region}"
    except (
        RuntimeError,
        OSError,
        subprocess.TimeoutExpired,
        KeyError,
        TypeError,
        ValueError,
    ) as error:
        out["result"] = "unverified"
        out["detail"] = str(error)
    return out


def control_url_reachable(url):
    """Probe TLS reachability of the worker enrollment origin."""
    out = {"check": "control_url_reachable", "url": url}
    if not url:
        out["result"] = "unverified"
        out["detail"] = (
            "no --control-url given: pass the catalog's control_url to verify worker reachability"
        )
        return out
    parsed = urlparse(url)
    if parsed.scheme != "https":
        out["result"] = "fail"
        out["detail"] = f"control_url is not https: {url}"
        return out
    try:
        request = urllib.request.Request(url, method="GET")
        with urllib.request.urlopen(request, timeout=15) as response:
            out["status_code"] = response.status
        # Any HTTP answer (404 included) proves DNS resolution and TLS trust from outside;
        # enrollment itself is authenticated, so the status text does not matter here.
        out["result"] = "pass"
        out["detail"] = f"reachable, TLS trusted, HTTP {out['status_code']}"
    except ssl.SSLCertVerificationError as error:
        out["result"] = "fail"
        out["detail"] = f"TLS verification failed; the worker's enroll would die: {error}"
    except Exception as error:  # DNS failure, timeout, refused: the worker's exact death
        out["result"] = "fail"
        out["detail"] = f"unreachable from outside: {type(error).__name__}: {error}"
    return out


def main():
    """Emit the selected read-only checks and fail if any check does not pass."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--project", help="accepted for compatibility with combined probe commands")
    parser.add_argument("--tenant", required=True)
    parser.add_argument("--region", default="eu-north1")
    parser.add_argument("--control-url", default="")
    parser.add_argument("--image-quota-only", action="store_true")
    parser.add_argument("--out", type=Path)
    args = parser.parse_args()
    report = {"image_quota_headroom": image_quota_headroom(args.tenant, args.region)}
    if not args.image_quota_only:
        report["control_url_reachable"] = control_url_reachable(args.control_url)
    for result in report.values():
        print(json.dumps(result))
    verdict = "pass" if all(r["result"] == "pass" for r in report.values()) else "fail"
    report["verdict"] = verdict
    text = json.dumps(report, indent=1) + "\n"
    if args.out:
        args.out.write_text(text)
    print("seam probe verdict:", verdict)
    raise SystemExit(0 if verdict == "pass" else 1)


if __name__ == "__main__":
    main()
