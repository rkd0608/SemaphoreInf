"""Contract checks for the Modal provider against a recorded fake of Modal's sandbox semantics."""

import io
import json
import subprocess
import sys
from types import SimpleNamespace

import pytest

from infra.validation import modal_provider


class NotFoundError(Exception):
    """Stands in for modal.exception.NotFoundError."""


class FakeModal:
    """Name+tags at create, list by tag, idempotent terminate, tunnels per encrypted port."""

    def __init__(self, fail_create=None):
        self.sandboxes = {}
        self.fail_create = fail_create  # None | "before" (nothing created) | "after" (created)
        self.created_kwargs = None
        self.exception = SimpleNamespace(NotFoundError=NotFoundError)
        fake = self

        class Image:
            def __init__(self, ref):
                self.ref = ref

            @staticmethod
            def from_registry(ref):
                return Image(ref)

            @staticmethod
            def from_id(image_id):
                return Image(image_id)

            def add_local_file(self, *_args, **_kwargs):
                return self

            def run_commands(self, *_args):
                return self

        class App:
            app_id = "ap-1"

            @staticmethod
            def lookup(_name, create_if_missing=False):
                return App()

        class Secret:
            @staticmethod
            def from_dict(values):
                return SimpleNamespace(values=values)

        class Sandbox:
            def __init__(self, name, tags, port):
                self.object_id = "sb-" + name
                self.tags, self.port, self.exited = tags, port, None

            def tunnels(self):
                return {self.port: SimpleNamespace(url=f"https://{self.object_id}.modal.example")}

            def get_tags(self):
                return self.tags

            def poll(self):
                return self.exited

            def terminate(self):
                self.exited = 137

            @staticmethod
            def create(*args, name, tags, encrypted_ports, **kwargs):
                fake.created_kwargs = dict(kwargs, args=args, name=name, tags=tags)
                if fake.fail_create == "before":
                    raise TimeoutError("lost before create")
                box = Sandbox(name, tags, encrypted_ports[0])
                fake.sandboxes[box.object_id] = box
                if fake.fail_create == "after":
                    raise TimeoutError("reply lost after create")
                return box

            @staticmethod
            def list(app_id, tags):
                return [
                    b
                    for b in fake.sandboxes.values()
                    if all(b.tags.get(k) == v for k, v in tags.items())
                ]

            @staticmethod
            def from_id(ref):
                if ref not in fake.sandboxes:
                    raise NotFoundError(ref)
                return fake.sandboxes[ref]

            @staticmethod
            def from_name(_app, name, include_terminated=False):
                for b in fake.sandboxes.values():
                    if b.tags.get(modal_provider.ALLOCATION_TAG) == name:
                        return b
                raise NotFoundError(name)

        class Volume:
            @staticmethod
            def from_name(name, **_kwargs):
                return SimpleNamespace(name=name)

        self.Image, self.App, self.Secret, self.Sandbox = Image, App, Secret, Sandbox
        self.Volume = Volume


SPEC = {"image": "python@sha256:" + "a" * 64, "port": 8998, "gpu": {"type": "H100", "count": 1}}
CONFIG = {
    "app_name": "sema-fleet",
    "control_url": "https://cp.example",
    "agent_binary": "/bin/true",
    "region": "us-east",
    "images": {},
    "agent_ttl": "10s",
}
REQ = {
    "allocation_id": "c1-ab",
    "cluster": "c1",
    "app": "moshi",
    "spec_sha256": "s" * 64,
    "spec": SPEC,
    "agent_token": "at_very_secret",
}


@pytest.fixture
def fake(monkeypatch):
    fake = FakeModal()
    monkeypatch.setattr(modal_provider, "_modal", lambda: fake)
    return fake


def test_create_tags_atomically_and_returns_tunnel_endpoint(fake):
    reply = modal_provider.create(REQ, CONFIG)
    assert reply == {"ok": True, "ref": "sb-c1-ab", "endpoint": "https://sb-c1-ab.modal.example"}
    kw = fake.created_kwargs
    assert kw["name"] == "c1-ab" and kw["tags"] == {
        "semaphore.cluster": "c1",
        "semaphore.allocation": "c1-ab",
    }
    assert kw["gpu"] == "H100" and kw["region"] == "us-east"
    assert "--slot-gpus" in kw["args"] and "env:SEMA_CONTAINER_RECEIPT" in kw["args"]
    # The token reaches the sandbox only as a Modal secret, never in argv.
    assert "at_very_secret" not in " ".join(kw["args"])
    assert kw["secrets"][0].values["SEMA_AGENT_TOKEN"] == "at_very_secret"


def test_failed_create_is_definite_only_when_provably_absent(fake):
    fake.fail_create = "before"
    assert modal_provider.create(REQ, CONFIG)["not_created"] is True
    fake.fail_create = "after"  # the sandbox exists although the reply was lost
    reply = modal_provider.create(REQ, CONFIG)
    assert reply["ok"] is False and reply["not_created"] is False


def test_list_reports_running_state_and_terminate_is_idempotent(fake):
    modal_provider.create(REQ, CONFIG)
    other = dict(REQ, allocation_id="c2-xx", cluster="c2")
    modal_provider.create(other, CONFIG)
    listed = modal_provider.list_resources({"cluster": "c1"}, CONFIG)["resources"]
    assert listed == [{"allocation_id": "c1-ab", "ref": "sb-c1-ab", "running": True}]
    assert modal_provider.terminate({"ref": "sb-c1-ab"}, CONFIG) == {"ok": True}
    assert (
        modal_provider.list_resources({"cluster": "c1"}, CONFIG)["resources"][0]["running"] is False
    )
    assert modal_provider.terminate({"ref": "sb-gone"}, CONFIG) == {"ok": True}


def test_main_never_echoes_secrets_and_refuses_credentialed_config(
    fake, monkeypatch, tmp_path, capsys
):
    config = tmp_path / "provider.json"
    config.write_text(json.dumps(CONFIG))
    monkeypatch.setenv("SEMA_MODAL_PROVIDER_CONFIG", str(config))
    monkeypatch.setattr(sys, "stdin", io.StringIO(json.dumps(REQ)))
    assert modal_provider.main(["x", "create"]) == 0
    out = capsys.readouterr()
    assert "at_very_secret" not in out.out + out.err
    config.write_text(json.dumps(dict(CONFIG, modal_token="nope")))
    monkeypatch.setattr(sys, "stdin", io.StringIO(json.dumps(REQ)))
    assert modal_provider.main(["x", "create"]) == 1
    reply = json.loads(capsys.readouterr().out)
    assert reply["ok"] is False and "not_created" not in reply


def test_build_context_digest_is_verified(tmp_path):
    bad = {
        "modal-dockerfile/x@sha256:" + "0" * 64: {
            "repo": str(tmp_path),
            "commit": "HEAD",
            "subdir": "x",
        }
    }
    with pytest.raises((ValueError, subprocess.CalledProcessError)):
        modal_provider.context_archive("modal-dockerfile/x@sha256:" + "0" * 64, bad)


def test_prebuilt_image_id_is_used_with_its_workdir(fake):
    ref = "modal-dockerfile/kyutai-labs/moshi@sha256:" + "6" * 64
    config = dict(CONFIG, images={ref: {"image_id": "im-123", "workdir": "/app"}})
    modal_provider.create(dict(REQ, spec=dict(SPEC, image=ref)), config)
    assert fake.created_kwargs["image"].ref == "im-123"
    assert fake.created_kwargs["workdir"] == "/app"


def test_cache_volume_and_env_are_mounted_for_replicas(fake):
    cache = {
        "volume": "s45-cache-x",
        "mount": "/root/.cache",
        "env": {"HF_HOME": "/root/.cache/hf"},
    }
    modal_provider.create(REQ, dict(CONFIG, cache=cache))
    kw = fake.created_kwargs
    assert kw["volumes"]["/root/.cache"].name == "s45-cache-x"
    assert kw["env"] == {"HF_HOME": "/root/.cache/hf"}
