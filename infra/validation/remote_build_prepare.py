"""Prepare an immutable, OFFLINE remote-build AMI pack. Never invokes Packer or AWS."""

import argparse
import base64
import hashlib
import ipaddress
import json
import re
import shutil
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
BINARIES = ("sema-app", "buildctl", "buildkitd", "rootlesskit", "slirp4netns", "runc")
RECIPE = (
    "provision.sh",
    "bootstrap.sh",
    "bootstrap.service",
    "buildkit.service",
    "run-attempt.sh",
    "verify-base.sh",
)


def encoded(value):
    """The exact manifest bytes installed in the image and pinned by the service."""
    return (json.dumps(value, sort_keys=True, indent=2) + "\n").encode()


def sha(data):
    """Return the unprefixed SHA-256 identity of exact bytes."""
    return hashlib.sha256(data).hexdigest()


def validate_manifest(manifest):
    """Validate public bake ingredients; an ingredient manifest is not a boot receipt."""
    fields = {
        "schema_version",
        "source_commit",
        "account",
        "region",
        "base_ami",
        "base_owner",
        "root_device",
        "kernel_release",
        "kernel_sha256",
        "packages_sha256",
        "supervisor_public_key",
        "transfer_ipv4",
        "dns_ipv4",
        "binaries",
        "recipe",
    }
    if not isinstance(manifest, dict) or set(manifest) != fields or manifest["schema_version"] != 1:
        raise ValueError("supply the exact remote-build image manifest schema")
    patterns = {
        "source_commit": r"[0-9a-f]{40}",
        "account": r"[0-9]{12}",
        "region": r"[a-z]{2}(?:-[a-z]+)+-[0-9]",
        "base_ami": r"ami-[0-9a-f]{17}",
        "base_owner": r"[0-9]{12}",
        "root_device": r"/dev/(?:sda1|xvda)",
        "kernel_release": r"[a-zA-Z0-9._+~-]{1,128}",
        "kernel_sha256": r"[0-9a-f]{64}",
        "packages_sha256": r"[0-9a-f]{64}",
    }
    for key, pattern in patterns.items():
        if not isinstance(manifest[key], str) or not re.fullmatch(pattern, manifest[key]):
            raise ValueError(f"invalid image pin: {key}")
    for key in ("binaries", "recipe"):
        pins = manifest[key]
        if not isinstance(pins, dict) or set(pins) != set(
            BINARIES if key == "binaries" else RECIPE
        ):
            raise ValueError("image inputs must match the fixed file allowlist")
        if any(
            not isinstance(v, str) or not re.fullmatch(r"[0-9a-f]{64}", v) for v in pins.values()
        ):
            raise ValueError("image inputs require exact SHA-256 digests")
    for key in ("transfer_ipv4", "dns_ipv4"):
        address = ipaddress.IPv4Address(manifest[key])
        if not any(
            address in ipaddress.IPv4Network(c)
            for c in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")
        ):
            raise ValueError("image network must use routed RFC1918 IPv4 addresses")
    key = manifest["supervisor_public_key"]
    if not isinstance(key, str) or len(key.split()) != 2 or key.split()[0] != "ssh-ed25519":
        raise ValueError("one uncommented Ed25519 public key is required")
    wire = base64.b64decode(key.split()[1], validate=True)
    if len(wire) != 51 or wire[:19] != b"\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20":
        raise ValueError("invalid Ed25519 public key encoding")
    return manifest


def prepare(config, inputs, output):
    """Copy allowlisted verified files and write a held private-network Packer recipe."""
    manifest = validate_manifest(config["manifest"])
    if set(config) != {"manifest", "bake"}:
        raise ValueError("unexpected preparation settings")
    bake = config["bake"]
    if not isinstance(bake, dict) or set(bake) != {
        "namespace",
        "subnet",
        "security_group",
        "ssh_username",
    }:
        raise ValueError("bake requires a separate reviewed private SSH network")
    for key, pattern in {
        "namespace": r"[a-z0-9-]{1,40}",
        "subnet": r"subnet-[0-9a-f]{17}",
        "security_group": r"sg-[0-9a-f]{17}",
        "ssh_username": r"[a-z_][a-z0-9_-]{0,31}",
    }.items():
        if not isinstance(bake[key], str) or not re.fullmatch(pattern, bake[key]):
            raise ValueError(f"invalid bake setting: {key}")
    data = {}
    for name in BINARIES:
        path = inputs / name
        if path.is_symlink() or not path.is_file() or path.stat().st_size > 256 << 20:
            raise ValueError(f"missing/bounded regular binary: {name}")
        content = path.read_bytes()
        if sha(content) != manifest["binaries"][name]:
            raise ValueError(f"binary digest differs: {name}")
        if (
            len(content) < 64
            or content[:6] != b"\x7fELF\x02\x01"
            or content[7] not in (0, 3)
            or content[18:20] != b"\x3e\x00"
        ):
            raise ValueError(f"binary is not Linux amd64 ELF: {name}")
        data[f"inputs/{name}"] = content
    for name in RECIPE:
        content = (ROOT / "infra/build-ami" / name).read_bytes()
        if sha(content) != manifest["recipe"][name]:
            raise ValueError(f"recipe source drift: {name}")
        data[f"recipe/{name}"] = content
    data.update(
        {
            "manifest.json": encoded(manifest),
            "inputs/binaries.sha256": "".join(
                f"{manifest['binaries'][n]}  {n}\n" for n in BINARIES
            ).encode(),
            "inputs/supervisor.pub": (manifest["supervisor_public_key"] + "\n").encode(),
            "inputs/transfer-ipv4": (manifest["transfer_ipv4"] + "\n").encode(),
            "inputs/dns-ipv4": (manifest["dns_ipv4"] + "\n").encode(),
        }
    )
    pin = sha(encoded(manifest))
    tags = {"semaphore:build-bake": bake["namespace"], "semaphore:build-manifest-sha256": pin}
    source = {
        "region": manifest["region"],
        "source_ami": manifest["base_ami"],
        "source_ami_filter": {
            "owners": [manifest["base_owner"]],
            "filters": {
                "architecture": "x86_64",
                "root-device-type": "ebs",
                "virtualization-type": "hvm",
            },
            "most_recent": False,
        },
        "ami_name": f"sema-build-{bake['namespace']}-{pin[:16]}",
        "instance_type": "c7i.xlarge",
        "subnet_id": bake["subnet"],
        "security_group_id": bake["security_group"],
        "associate_public_ip_address": False,
        "ssh_interface": "private_ip",
        "ssh_username": bake["ssh_username"],
        "ssh_clear_authorized_keys": True,
        "ssh_disable_agent_forwarding": True,
        "ssh_timeout": "5m",
        "ssh_read_write_timeout": "5m",
        # Trusted bake cloud-init obtains only Packer's temporary public SSH key.
        # No instance role is attached. The disposable runtime VM disables metadata.
        "metadata_options": {
            "http_endpoint": "enabled",
            "http_tokens": "required",
            "http_put_response_hop_limit": 1,
        },
        "encrypt_boot": True,
        "force_deregister": False,
        "force_delete_snapshot": False,
        "launch_block_device_mappings": [
            {
                "device_name": manifest["root_device"],
                "volume_type": "gp3",
                "volume_size": 40,
                "encrypted": True,
                "delete_on_termination": True,
            }
        ],
        "tags": tags,
        "run_tags": tags,
        "run_volume_tags": tags,
        "snapshot_tags": tags,
    }
    template = {
        "packer": {
            "required_version": "= 1.14.0",
            "required_plugins": {
                "amazon": {"source": "github.com/hashicorp/amazon", "version": "= 1.8.4"}
            },
        },
        "source": {"amazon-ebs": {"remote_build": source}},
        "build": [
            {
                "sources": ["source.amazon-ebs.remote_build"],
                "provisioner": [
                    {"shell": {"inline": ["mkdir -m 0700 /tmp/sema-build-bake"]}},
                    {
                        "file": {
                            "source": "${path.root}/payload/",
                            "destination": "/tmp/sema-build-bake/",
                        }
                    },
                    {
                        "shell": {
                            "inline": [
                                "sudo sh /tmp/sema-build-bake/recipe/verify-base.sh "
                                "/tmp/sema-build-bake/manifest.json",
                                "sudo sh /tmp/sema-build-bake/recipe/provision.sh "
                                "/tmp/sema-build-bake/inputs",
                                "sudo install -m 0644 /tmp/sema-build-bake/manifest.json "
                                "/etc/sema-build/image-manifest.json",
                                "sudo rm -rf /tmp/sema-build-bake",
                            ]
                        }
                    },
                ],
                "post-processor": [
                    {"manifest": {"output": "packer-manifest.json", "strip_path": True}}
                ],
            }
        ],
    }
    # No launcher, AWS SDK, credentials, schedule, or subprocess is used by this command.
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    try:
        for name, content in data.items():
            path = output / "payload" / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)
        (output / "remote-build.pkr.json").write_bytes(encoded(template))
        receipt = {
            "schema_version": 1,
            "execution_status": "not_run",
            "launch_ready": False,
            "paid_run_started": False,
            "ami_manifest_sha256": "sha256:" + pin,
            "files": {
                str(p.relative_to(output)): sha(p.read_bytes())
                for p in sorted(output.rglob("*"))
                if p.is_file()
            },
            "scope": {
                "account": manifest["account"],
                "region": manifest["region"],
                "namespace": bake["namespace"],
                "peak_bake_instances": 1,
                "instance_type": "c7i.xlarge",
                "root_gib": 40,
            },
            "requires": [
                "fresh exact paid bake approval and registered deadline/cleanup owner",
                "STS account, base owner/root/encryption and private subnet/SSH-only SG readback",
                "private route from operator; pinned Packer executable and Amazon plugin",
                "review of bake temporary key/instance/ENI/volume cleanup and retained "
                "AMI/snapshots",
                "native CPU fault row followed by separate real-model GPU row; raw evidence review",
            ],
        }
        (output / "preparation.json").write_bytes(encoded(receipt))
        return receipt
    except BaseException:
        shutil.rmtree(output)
        raise


def verify_pack(output):
    """Refuse a changed, extra, symlinked or incomplete prepared pack before later review."""
    receipt_path = output / "preparation.json"
    if receipt_path.is_symlink():
        raise ValueError("preparation receipt must be a regular local file")
    receipt = json.loads(receipt_path.read_bytes())
    paths = [p for p in output.rglob("*") if p.is_file() or p.is_symlink()]
    actual = {}
    for path in paths:
        if path.is_symlink():
            raise ValueError("prepared pack contains a symlink")
        if path != receipt_path:
            actual[str(path.relative_to(output))] = sha(path.read_bytes())
    if actual != receipt["files"]:
        raise ValueError("prepared pack changed; create a fresh candidate")
    manifest = validate_manifest(json.loads((output / "payload/manifest.json").read_bytes()))
    if "sha256:" + sha(encoded(manifest)) != receipt["ami_manifest_sha256"]:
        raise ValueError("preparation manifest pin differs")
    return receipt


def input_template():
    """Write current recipe pins while leaving unobserved environment identities invalid."""
    return {
        "manifest": {
            "schema_version": 1,
            **dict.fromkeys(
                (
                    "source_commit",
                    "account",
                    "region",
                    "base_ami",
                    "base_owner",
                    "root_device",
                    "kernel_release",
                    "kernel_sha256",
                    "packages_sha256",
                    "supervisor_public_key",
                    "transfer_ipv4",
                    "dns_ipv4",
                ),
                "REQUIRED_REVIEWED_VALUE",
            ),
            "binaries": dict.fromkeys(BINARIES, "REQUIRED_REVIEWED_SHA256"),
            "recipe": {n: sha((ROOT / "infra/build-ami" / n).read_bytes()) for n in RECIPE},
        },
        "bake": dict.fromkeys(
            ("namespace", "subnet", "security_group", "ssh_username"), "REQUIRED_REVIEWED_VALUE"
        ),
    }


def main():
    """Prepare only. Packer init/build and every cloud operation remain operator-held."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", type=Path)
    parser.add_argument("--inputs", type=Path)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--verify", action="store_true")
    parser.add_argument("--write-template", action="store_true")
    args = parser.parse_args()
    if args.write_template:
        if args.config or args.inputs or args.verify:
            parser.error("template generation takes only --out and --write-template")
        with args.out.open("xb") as target:
            target.write(encoded(input_template()))
    elif args.verify:
        if args.config or args.inputs:
            parser.error("verification takes only --out and --verify")
        verify_pack(args.out)
    else:
        if not args.config or not args.inputs:
            parser.error("preparation requires --config and --inputs")
        prepare(json.loads(args.config.read_bytes()), args.inputs, args.out)


if __name__ == "__main__":
    main()
