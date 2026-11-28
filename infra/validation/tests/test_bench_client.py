"""Plan-23 in-region load client: add to a kept stack, remove before staging teardown."""

import json
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import bench_client

TFVARS = {
    "region": "eu-north-1",
    "account_id": "0123",
    "run_id": "s5-x",
    "relay_ami": "ami-1",
    "api_hostname": "api.example.test",
}


def show():
    rows = {
        "aws_vpc.staging": {"id": "vpc-1"},
        "aws_subnet.services[0]": {"id": "subnet-s0"},
        "aws_subnet.services[1]": {"id": "subnet-s1"},
        "aws_security_group.endpoints": {"id": "sg-end"},
        'aws_security_group.edge["public"]': {"id": "sg-pub"},
        'aws_security_group.edge["internal"]': {"id": "sg-int"},
        "aws_s3_bucket.artifacts": {"id": "s5-x-artifacts-1"},
        "aws_eip.nat": {"public_ip": "198.51.100.7"},
        'aws_lb.api["public"]': {"dns_name": "w0pub-1.elb.example"},
        'aws_lb.api["internal"]': {"dns_name": "internal-w0int-1.elb.example"},
    }
    resources = [{"address": a, "values": v} for a, v in rows.items()]
    return {"values": {"root_module": {"resources": resources}}}


def test_facts_come_from_the_kept_stacks_state():
    facts = bench_client.staging_facts(show(), TFVARS)
    assert facts == {
        "region": "eu-north-1",
        "account_id": "0123",
        "run_id": "s5-x",
        "vpc_id": "vpc-1",
        "subnet_id": "subnet-s0",
        "endpoints_security_group_id": "sg-end",
        "public_edge_security_group_id": "sg-pub",
        "artifact_bucket": "s5-x-artifacts-1",
        "nat_cidr": "198.51.100.7/32",
        "ami": "ami-1",
        "public_edge_dns": "w0pub-1.elb.example",
        "api_hostname": "api.example.test",
    }


def test_a_partly_applied_stack_is_refused():
    partial = show()
    partial["values"]["root_module"]["resources"].pop(0)
    with pytest.raises(ValueError, match="aws_vpc.staging"):
        bench_client.staging_facts(partial, TFVARS)


class FakeNebius:
    def __init__(self, rules=()):
        self.rules, self.calls = [dict(r) for r in rules], []

    def __call__(self, *args):
        self.calls.append(args)
        if args[:3] == ("vpc", "security-rule", "list"):
            return {"items": self.rules}
        if args[:3] == ("vpc", "security-rule", "delete"):
            self.rules = [r for r in self.rules if r["metadata"]["id"] != args[4]]
        if args[:3] == ("vpc", "security-rule", "create"):
            cidr = args[args.index("--ingress-source-cidrs") + 1]
            name = args[args.index("--name") + 1]
            self.rules.append(
                {
                    "metadata": {"id": "r-new", "name": name},
                    "spec": {"ingress": {"source_cidrs": [cidr]}},
                }
            )
        return {}


def rule(cidr, name=bench_client.RAW_RULE_NAME, ident="r-old"):
    return {"metadata": {"id": ident, "name": name}, "spec": {"ingress": {"source_cidrs": [cidr]}}}


def creates(nebius):
    return [c for c in nebius.calls if c[:3] == ("vpc", "security-rule", "create")]


def test_raw_container_admits_the_nat_once():
    nebius = FakeNebius([rule("71.63.80.157/32", name="echo-ingress", ident="r-op")])
    bench_client.admit_on_raw_container(nebius, "g", "198.51.100.7/32")
    bench_client.admit_on_raw_container(nebius, "g", "198.51.100.7/32")
    assert len(creates(nebius)) == 1
    # The operator's own rule is never touched.
    assert any(r["metadata"]["id"] == "r-op" for r in nebius.rules)


def test_a_stale_client_rule_is_replaced():
    nebius = FakeNebius([rule("203.0.113.1/32")])
    bench_client.admit_on_raw_container(nebius, "g", "198.51.100.7/32")
    assert ("vpc", "security-rule", "delete", "--id", "r-old") in nebius.calls
    assert len(creates(nebius)) == 1


class FakeShell:
    def __init__(self, *, left=None):
        # Real Terraform state: resources after apply, none after destroy (unless stuck).
        self.calls, self.left, self.state = [], left, ""

    def run(self, argv, *, cwd=None, timeout=1800):
        self.calls.append(argv)
        if argv[0] == "terraform" and argv[2] == "show":
            return json.dumps(show())
        if argv[0] == "terraform" and argv[2] == "output":
            return json.dumps(
                {"instance_id": {"value": "i-c"}, "security_group_id": {"value": "sg-c"}}
            )
        if argv[0] == "terraform" and argv[2] == "apply":
            self.state = "aws_instance.client\n"
        if argv[0] == "terraform" and argv[2] == "destroy":
            self.state = self.left or ""
        if argv[0] == "terraform" and argv[2:4] == ["state", "list"]:
            return self.state
        if "describe-instance-information" in argv:
            return json.dumps({"InstanceInformationList": [{"PingStatus": "Online"}]})
        return ""


@pytest.fixture
def work(tmp_path):
    staging = tmp_path / "terraform" / "staging"
    staging.mkdir(parents=True)
    (staging / "w0.tfvars.json").write_text(json.dumps(TFVARS))
    return tmp_path


def test_up_records_the_client_stages_the_cli_and_admits_the_nat(work):
    shell, nebius = FakeShell(), FakeNebius()
    client = bench_client.up(work, Path("/assets/sema-linux"), "g", shell=shell, nebius=nebius)
    assert client["instance_id"] == "i-c" and client["nat_cidr"] == "198.51.100.7/32"
    assert json.loads((work / "bench-client.json").read_text()) == client
    applied = next(c for c in shell.calls if c[0] == "terraform" and c[2] == "apply")
    assert "-var-file=client.tfvars.json" in applied
    tfvars = json.loads((work / "terraform/bench-client/client.tfvars.json").read_text())
    assert tfvars["nat_cidr"] == "198.51.100.7/32" and tfvars["subnet_id"] == "subnet-s0"
    # Only the module's own variables go to Terraform; the DNS facts stay in the record.
    assert "public_edge_dns" not in tfvars and client["public_edge_dns"] == "w0pub-1.elb.example"
    upload = next(c for c in shell.calls if "s3" in c and "cp" in c)
    assert upload[-1] == "s3://s5-x-artifacts-1/bench/sema-app"
    assert creates(nebius)


def test_down_removes_rule_and_client_and_only_then_forgets_it(work):
    shell, nebius = FakeShell(), FakeNebius([rule("198.51.100.7/32")])
    bench_client.up(work, Path("/b"), "g", shell=shell, nebius=nebius)
    assert bench_client.down(work, shell=shell, nebius=nebius) == []
    assert any(c[0] == "terraform" and c[2] == "destroy" for c in shell.calls)
    assert not [r for r in nebius.rules if r["metadata"]["name"] == bench_client.RAW_RULE_NAME]
    assert not (work / "bench-client.json").exists()


def test_down_reports_leftovers_and_keeps_the_record(work):
    shell = FakeShell()
    bench_client.up(work, Path("/b"), None, shell=shell, nebius=FakeNebius())
    shell.left = "aws_instance.client\n"
    errors = bench_client.down(work, shell=shell, nebius=FakeNebius())
    assert errors and "left in state" in errors[0]
    assert (work / "bench-client.json").exists()


def test_down_without_a_client_does_nothing(work):
    shell = FakeShell()
    assert bench_client.down(work, shell=shell) == []
    assert shell.calls == []


def test_down_treats_a_never_applied_client_as_clean(work):
    """An init or first apply that failed must not leave teardown stuck."""
    shell = FakeShell()
    bench_client.client_dir(work).mkdir(parents=True)
    assert bench_client.down(work, shell=shell) == []
    assert not any(c[0] == "terraform" and c[2] == "destroy" for c in shell.calls)
    assert any(c[0] == "terraform" and c[2] == "init" for c in shell.calls)


def test_raw_container_serves_wss_with_a_certificate_for_its_own_address():
    import raw_container

    command = raw_container.tls_start_command("89.169.108.78")
    assert "subjectAltName=IP:89.169.108.78" in command and "-days 7" in command
    assert "TLS_CERT=cert.pem TLS_KEY=key.pem nohup python3 server.py" in command
    with pytest.raises(ValueError):
        raw_container.tls_start_command("89.169.108.78; rm -rf /")


def test_up_records_the_live_raw_endpoint_and_its_certificate(work):
    client = bench_client.up(
        work,
        Path("/b"),
        "g",
        raw_endpoint="wss://89.169.1.2:8765/echo",
        raw_ca="-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----\n",
        shell=FakeShell(),
        nebius=FakeNebius(),
    )
    assert client["raw_endpoint"] == "wss://89.169.1.2:8765/echo"
    assert client["raw_ca"].startswith("-----BEGIN CERTIFICATE-----")


@pytest.mark.parametrize(
    "lane, endpoint",
    [
        ("phase1", "ws://1.2.3.4:8765/echo"),  # no TLS
        ("phase1", "https://1.2.3.4:8765/v1/completions"),  # the vLLM container on phase 1
        ("phase2", "wss://1.2.3.4:8765/echo"),  # the echo container on phase 2
    ],
)
def test_client_up_refuses_a_raw_container_of_the_wrong_lane_or_without_tls(
    tmp_path, monkeypatch, lane, endpoint
):
    import bench_launch

    raw = tmp_path / "raw"
    raw.mkdir()
    (raw / "result.json").write_text(
        json.dumps({"status": "pass", "kept_alive": True, "endpoint": endpoint, "ca_file": "c"})
    )
    plan = {"inputs": {"run_id": "r"}, "bench": {"lane": lane}}
    monkeypatch.setattr(bench_launch, "kept_work", lambda packet: (tmp_path, plan))
    monkeypatch.setattr(bench_launch, "owner_and_idle_except", lambda run_id: "writer")
    with pytest.raises(ValueError, match=f"the {lane} lane needs"):
        bench_launch.client_up(tmp_path, raw)


def test_a_live_raw_container_can_be_torn_down_after_the_code_moved_on(monkeypatch):
    """Editing the echo server or runner must never strand a live container."""
    import raw_container

    plan = (
        json.loads(
            (
                Path(__file__).resolve().parents[3]
                / "dist/bench-raw-container-20261127/raw-plan.json"
            ).read_text()
        )
        if (
            Path(__file__).resolve().parents[3] / "dist/bench-raw-container-20261127/raw-plan.json"
        ).exists()
        else None
    )
    if plan is None:
        pytest.skip("no frozen raw plan in this checkout")
    monkeypatch.setattr(raw_container, "digest", lambda path: "drifted")
    with pytest.raises(ValueError):
        raw_container.validate(plan)
    raw_container.validate(plan, teardown_only=True)
