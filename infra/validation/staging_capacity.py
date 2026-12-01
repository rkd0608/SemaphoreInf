"""Resolve staging capacity independently of the workload and AWS account."""

import argparse
import json

# x86_64 types used by the current staging images. Values are default vCPUs.
CPU_TYPES = {
    "m5.xlarge": 4,
    "t2.small": 1,
    "t2.medium": 2,
    "t3.small": 2,
    "t3.medium": 2,
    "t3.large": 2,
    "t3.xlarge": 4,
}
H100_TYPE = "p5.4xlarge"


def resolve(
    *,
    window="w0",
    standard_vcpus=12,
    gateway_count=2,
    service_type=None,
    relay_type="t3.small",
    builder_type="t3.small",
    worker_type=None,
    worker_count=None,
    nebius_gpu=False,
    nebius_gpu_type="L40S",
    nebius_gpu_count=1,
    build_worker_ami=None,
):
    """Compute peak vCPUs per quota family with a builder-before-workers schedule."""
    if window not in ("w0", "w1", "w2", "w3") or gateway_count not in (1, 2):
        raise ValueError("select window w0-w3 and one or two gateways")
    if type(standard_vcpus) is not int or standard_vcpus < 1:
        raise ValueError("Standard vCPU budget must be a positive integer")
    gpu = window in ("w2", "w3")
    service_type = service_type or ("t2.small" if standard_vcpus < 14 else "t3.small")
    worker_type = worker_type or (H100_TYPE if gpu else "t3.small")
    if type(nebius_gpu_count) is not int or nebius_gpu_count not in (1, 2):
        raise ValueError("select one or two single-GPU Nebius workers explicitly")
    if not nebius_gpu and nebius_gpu_count != 1:
        raise ValueError("Nebius worker count requires Nebius GPU mode")
    if worker_count is None:
        worker_count = nebius_gpu_count if nebius_gpu else (2 if window in ("w1", "w3") else 1)
    if nebius_gpu and (
        window != "w1" or worker_count != nebius_gpu_count or worker_type not in CPU_TYPES
    ):
        raise ValueError(
            "Nebius GPU workers must match the explicit count on a W1 CPU control plane"
        )
    if nebius_gpu and nebius_gpu_type not in ("L40S", "H100"):
        raise ValueError("unsupported R7 GPU type")
    if build_worker_ami is None:
        build_worker_ami = not nebius_gpu
    if type(build_worker_ami) is not bool or (not build_worker_ami and not nebius_gpu):
        raise ValueError("only the Nebius GPU suite can omit the AWS worker image")
    if type(worker_count) is not int or worker_count < 1 or (window == "w0" and worker_count != 1):
        raise ValueError("choose a positive worker count; W0 runs one fixture worker at a time")
    if any(kind not in CPU_TYPES for kind in (service_type, relay_type, builder_type)):
        raise ValueError("unsupported CPU type for a staging service, relay or builder")
    if (gpu and worker_type != H100_TYPE) or (not gpu and worker_type not in CPU_TYPES):
        raise ValueError("choose a CPU worker for W0/W1 or p5.4xlarge for W2/W3")
    # Service hosts: API, controller, ClickHouse analytics (ADR-101) and the gateways.
    base = (3 + gateway_count) * CPU_TYPES[service_type] + CPU_TYPES[relay_type]
    cpu_workers = 0 if gpu or nebius_gpu else worker_count * CPU_TYPES[worker_type]
    peak = base + max(CPU_TYPES[builder_type] if build_worker_ami else 0, cpu_workers)
    if peak > standard_vcpus:
        raise ValueError(
            f"selected topology requires {peak} Standard vCPUs, budget is {standard_vcpus}"
        )
    return {
        "window": window,
        "standard_vcpu_budget": standard_vcpus,
        "required_standard_vcpus": peak,
        "required_p_family_vcpus": 16 * worker_count if gpu else 0,
        "h100_count": worker_count if gpu else 0,
        "gateway_count": gateway_count,
        "service_instance_type": service_type,
        "relay_instance_type": relay_type,
        "builder_instance_type": builder_type,
        "worker_instance_type": worker_type,
        "peak_worker_count": worker_count,
        **(
            {"nebius_gpu": True, f"nebius_{nebius_gpu_type.lower()}_count": nebius_gpu_count}
            if nebius_gpu
            else {}
        ),
        **({"build_worker_ami": False} if not build_worker_ami else {}),
    }


def capacity_args(parser):
    """Share the same capacity knobs between previews and the W0 freeze."""
    parser.add_argument("--standard-vcpus", type=int, default=12)
    parser.add_argument("--gateway-count", type=int, choices=(1, 2), default=2)
    parser.add_argument("--service-type", choices=CPU_TYPES)
    parser.add_argument("--relay-type", choices=CPU_TYPES, default="t3.small")
    parser.add_argument("--builder-type", choices=CPU_TYPES, default="t3.small")
    parser.add_argument("--worker-type", choices=(*CPU_TYPES, H100_TYPE))
    parser.add_argument("--worker-count", type=int)
    parser.add_argument(
        "--nebius-gpu", action="store_true", help="R7: one Nebius GPU, AWS CPU services only"
    )
    parser.add_argument(
        "--nebius-gpu-count",
        type=int,
        choices=(1, 2),
        default=1,
        help="Explicit single-GPU worker count; two enables paired warm-floor experiments",
    )


if __name__ == "__main__":
    parser = argparse.ArgumentParser(
        description="Preview staging capacity; no AWS calls or launch."
    )
    parser.add_argument("--window", choices=("w0", "w1", "w2", "w3"), default="w0")
    capacity_args(parser)
    try:
        print(json.dumps(resolve(**vars(parser.parse_args())), indent=2))
    except ValueError as error:
        parser.error(str(error))
