"""R7 freezes one L40S without allocating an AWS GPU or permitting CPU fallback."""

import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import staging_nebius as sn
from staging_capacity import resolve
from test_staging_nebius import NEBIUS, WORKER


def l40s():
    return {
        **NEBIUS,
        "region": "eu-north1",
        "platform": "gpu-l40s-a",
        "preset": "1gpu-8vcpu-32gb",
        "gpu": {"type": "L40S", "count": 1},
        "gpu_profile_path": "/opt/semaphore/gpu-profile.json",
        "gpu_profile_sha256": "b" * 64,
        "cap": 1,
        # A GPU placement's supply check needs its tenant (provider supply gate, aab8146).
        "tenant": "tenant-e00m5gz4brmqv4maec",
    }


def test_r7_capacity_keeps_nebius_gpu_out_of_aws_cpu_and_p_quotas():
    c = resolve(window="w1", standard_vcpus=9, nebius_gpu=True, worker_count=1)
    assert c["required_standard_vcpus"] == 7
    assert c["build_worker_ami"] is False
    assert c["required_p_family_vcpus"] == 0
    assert c["h100_count"] == 0
    assert c["nebius_l40s_count"] == 1
    assert c["peak_worker_count"] == 1
    for options in ({"window": "w0"}, {"worker_count": 2}, {"worker_type": "p5.4xlarge"}):
        with pytest.raises(ValueError):
            resolve(nebius_gpu=True, **options)


def test_r7_m5_services_fit_exact_launcher_budget():
    options = {
        "window": "w1",
        "gateway_count": 2,
        "service_type": "m5.xlarge",
        "relay_type": "t2.small",
        "builder_type": "t2.small",
        "worker_type": "t2.small",
        "worker_count": 1,
        "nebius_gpu": True,
    }
    capacity = resolve(standard_vcpus=32, **options)
    assert capacity["required_standard_vcpus"] == 21
    assert capacity["required_p_family_vcpus"] == 0
    assert capacity["nebius_l40s_count"] == 1
    with pytest.raises(ValueError, match="requires 21 Standard vCPUs"):
        resolve(standard_vcpus=20, **options)
    historical = resolve(standard_vcpus=32, build_worker_ami=True, **options)
    assert historical["required_standard_vcpus"] == 22


def test_plan28_explicit_two_worker_capacity_and_provider_cap_agree():
    capacity = resolve(window="w1", nebius_gpu=True, nebius_gpu_type="H100", nebius_gpu_count=2)
    assert capacity["peak_worker_count"] == capacity["nebius_h100_count"] == 2
    assert capacity["required_p_family_vcpus"] == 0
    assert (
        capacity["required_standard_vcpus"]
        == resolve(window="w1", nebius_gpu=True)["required_standard_vcpus"]
    )
    profile = sn.fleet_catalog(aws=None, nebius={**l40s(), "cap": 2}, **WORKER)["profiles"][0]
    assert profile["max_allocations"] == 2
    assert profile["config"]["gpu"]["count"] == 1
    with pytest.raises(ValueError):
        resolve(window="w1", nebius_gpu=True, worker_count=2)
    with pytest.raises(ValueError):
        resolve(nebius_gpu_count=2)
    with pytest.raises(ValueError):
        resolve(window="w1", nebius_gpu=True, nebius_gpu_count=3)


def test_two_worker_freeze_rejects_a_one_worker_provider_before_cloud_reads(tmp_path):
    from staging_freeze import freeze

    class NoCloud:
        def run(self, *args, **kwargs):
            raise AssertionError("mismatched capacity reached a cloud call")

    with pytest.raises(ValueError, match="profile cap must match"):
        freeze(
            {"region": "eu-north-1", "account_id": "fixture"},
            tmp_path,
            subject="test-subject",
            operator_cidr="192.0.2.1/32",
            cloud=NoCloud(),
            suite=True,
            nebius=l40s(),
            nebius_gpu=True,
            nebius_gpu_count=2,
        )


def test_r7_catalog_contains_only_the_exact_gpu_placement():
    cat = sn.fleet_catalog(aws=None, nebius=l40s(), **WORKER)
    assert [p["name"] for p in cat["profiles"]] == ["nebius-l40s"]
    p = cat["profiles"][0]
    assert p["config"]["gpu"] == {"type": "L40S", "count": 1}
    assert p["config"]["gpu_profile_sha256"] == "b" * 64
    assert p["config"]["gpu_profile_path"] == "/opt/semaphore/gpu-profile.json"
    assert p["max_allocations"] == 1


def test_h100_catalog_and_capacity_pin_the_exact_same_nebius_shape():
    gpu = {"type": "H100", "count": 1}
    nebius = {**l40s(), "platform": "gpu-h100-sxm", "preset": "1gpu-16vcpu-200gb", "gpu": gpu}
    catalog = sn.fleet_catalog(aws=None, nebius=nebius, **WORKER)
    assert sn.profile_names(catalog) == ["nebius-h100"]
    assert catalog["profiles"][0]["config"]["gpu"] == gpu
    assert set(sn.placement_table({"nebius": nebius, "worker_hourly_cost_micros": 1})) == {
        "nebius-h100"
    }
    capacity = resolve(window="w1", nebius_gpu=True, nebius_gpu_type="H100")
    assert capacity["nebius_h100_count"] == 1
    assert capacity["required_p_family_vcpus"] == 0


@pytest.mark.parametrize(
    "change",
    [
        {"gpu": {"type": "L4", "count": 1}},
        {"gpu": {"type": "L40S", "count": 2}},
        {"gpu": {"type": "", "count": 0}},
        {"gpu_profile_sha256": ""},
        {"gpu_profile_path": "/tmp/profile'bad"},
        {"platform": "cpu-d3"},
        {"preset": "2vcpu-8gb"},
        {"refusing": {"project": "project-e00refusing"}},
    ],
)
def test_malformed_gpu_input_is_never_silently_made_cpu(change):
    with pytest.raises(ValueError):
        sn.nebius_worker_profile(
            {**l40s(), **change},
            **{k: v for k, v in WORKER.items() if k != "ice_udp_port"},
        )


def h100_set():
    return {**l40s(), "platform": "gpu-h100-sxm", "preset": "8gpu-128vcpu-1600gb", "gpu": {"type": "H100", "count": 8}}


def test_an_8_gpu_h100_placement_spends_eight_gpu_quota_units():
    """Plan 38 M5: the whole 8-GPU machine is one worker; its quota is counted in GPUs."""
    profile = sn.nebius_worker_profile(h100_set(), **{k: v for k, v in WORKER.items() if k != "ice_udp_port"})
    assert profile["preset"] == "8gpu-128vcpu-1600gb"
    assert profile["gpu"] == {"type": "H100", "count": 8}
    assert profile["supply"]["quotas"] == [{"name": "compute.instance.gpu.h100", "units": 8}]


@pytest.mark.parametrize(
    "change",
    [
        {"preset": "1gpu-16vcpu-200gb"},
        {"gpu": {"type": "H100", "count": 4}},
        {"cap": 2},
    ],
)
def test_an_8_gpu_placement_must_match_its_preset_and_run_alone(change):
    with pytest.raises(ValueError):
        sn.nebius_worker_profile({**h100_set(), **change}, **{k: v for k, v in WORKER.items() if k != "ice_udp_port"})
