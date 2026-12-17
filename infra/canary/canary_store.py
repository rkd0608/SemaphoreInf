"""Where canary results, the run lock and metrics go: S3 and CloudWatch, or a local directory.

The AWS backends shell out to the `aws` CLI (as infra/deploy does), so the canary needs no
Python dependencies in CodeBuild.
"""

from __future__ import annotations

import hashlib
import json
import subprocess
import tempfile
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from pathlib import Path

REGION = "eu-north-1"
NAMESPACE = "Semafore/Canary"
LOCK_KEY = "canary/lock.json"
RESULTS_PREFIX = "canary/results/"
GPU_STARTS_PREFIX = "canary/gpu-starts/"


class Store:
    """A small key-value store of JSON documents."""

    def put_json(self, key: str, value: dict) -> None:
        raise NotImplementedError

    def get_json(self, key: str) -> dict | None:
        raise NotImplementedError

    def keys(self, prefix: str) -> list[str]:
        raise NotImplementedError

    def create_json(self, key: str, value: dict) -> bool:
        """Write only if the key does not exist; False when it already does."""
        raise NotImplementedError

    def delete(self, key: str) -> None:
        raise NotImplementedError

    def get_with_etag(self, key: str) -> tuple[dict | None, str]:
        """The document and a version tag for `replace_json`."""
        raise NotImplementedError

    def replace_json(self, key: str, value: dict, etag: str) -> bool:
        """Overwrite only if the document still has `etag`; False when it changed."""
        raise NotImplementedError


class LocalStore(Store):
    """A directory; used by tests and by runs without an environment bucket."""

    def __init__(self, root: Path):
        self.root = root

    def _path(self, key: str) -> Path:
        if ".." in key.split("/"):
            raise ValueError("bad key")
        return self.root / key

    def put_json(self, key: str, value: dict) -> None:
        path = self._path(key)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")

    def get_json(self, key: str) -> dict | None:
        path = self._path(key)
        return json.loads(path.read_text()) if path.exists() else None

    def keys(self, prefix: str) -> list[str]:
        base = self._path(prefix.rstrip("/")) if prefix.endswith("/") else self._path(prefix).parent
        if not base.exists():
            return []
        found = [str(p.relative_to(self.root)) for p in base.rglob("*") if p.is_file()]
        return sorted(k for k in found if k.startswith(prefix))

    def create_json(self, key: str, value: dict) -> bool:
        path = self._path(key)
        path.parent.mkdir(parents=True, exist_ok=True)
        try:
            with path.open("x") as handle:
                handle.write(json.dumps(value))
        except FileExistsError:
            return False
        return True

    def delete(self, key: str) -> None:
        self._path(key).unlink(missing_ok=True)

    def get_with_etag(self, key: str) -> tuple[dict | None, str]:
        path = self._path(key)
        if not path.exists():
            return None, ""
        data = path.read_bytes()
        return json.loads(data), hashlib.sha256(data).hexdigest()

    def replace_json(self, key: str, value: dict, etag: str) -> bool:
        if self.get_with_etag(key)[1] != etag:
            return False
        self._path(key).write_text(json.dumps(value))
        return True


AwsCall = Callable[..., str]


def aws_cli(*args: str, stdin: bytes | None = None, timeout: int = 120) -> str:
    done = subprocess.run(
        ["aws", "--region", REGION, "--output", "json", *args],
        input=stdin,
        capture_output=True,
        timeout=timeout,
        check=False,
    )
    if done.returncode != 0:
        raise RuntimeError(
            f"aws {' '.join(args[:2])} failed: {done.stderr.decode(errors='replace')[-800:]}"
        )
    return done.stdout.decode()


class S3Store(Store):
    """The environment's artifact bucket (the release role may already write there)."""

    def __init__(self, bucket: str, aws: AwsCall = aws_cli):
        if not bucket:
            raise ValueError("no results bucket")
        self.bucket, self.aws = bucket, aws

    def _put(self, key: str, value: dict, *extra: str) -> None:
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as handle:
            handle.write(json.dumps(value, indent=2, sort_keys=True))
            name = handle.name
        try:
            self.aws(
                "s3api",
                "put-object",
                "--bucket",
                self.bucket,
                "--key",
                key,
                "--body",
                name,
                "--content-type",
                "application/json",
                *extra,
            )
        finally:
            Path(name).unlink(missing_ok=True)

    def put_json(self, key: str, value: dict) -> None:
        self._put(key, value)

    def get_json(self, key: str) -> dict | None:
        try:
            return json.loads(
                self.aws("s3", "cp", "--only-show-errors", f"s3://{self.bucket}/{key}", "-")
                or "null"
            )
        except RuntimeError as error:
            if "404" in str(error) or "NoSuchKey" in str(error) or "Not Found" in str(error):
                return None
            raise

    def keys(self, prefix: str) -> list[str]:
        listed = json.loads(
            self.aws("s3api", "list-objects-v2", "--bucket", self.bucket, "--prefix", prefix)
            or "{}"
        )
        return sorted(item["Key"] for item in listed.get("Contents") or [])

    def create_json(self, key: str, value: dict) -> bool:
        try:
            self._put(key, value, "--if-none-match", "*")
        except RuntimeError as error:
            if "PreconditionFailed" in str(error) or "412" in str(error):
                return False
            raise
        return True

    def delete(self, key: str) -> None:
        self.aws("s3api", "delete-object", "--bucket", self.bucket, "--key", key)

    def get_with_etag(self, key: str) -> tuple[dict | None, str]:
        with tempfile.TemporaryDirectory() as scratch:
            target = Path(scratch) / "object.json"
            try:
                head = json.loads(
                    self.aws(
                        "s3api", "get-object", "--bucket", self.bucket, "--key", key, str(target)
                    )
                    or "{}"
                )
            except RuntimeError as error:
                if "NoSuchKey" in str(error) or "404" in str(error):
                    return None, ""
                raise
            return json.loads(target.read_text() or "null"), str(head.get("ETag", ""))

    def replace_json(self, key: str, value: dict, etag: str) -> bool:
        try:
            self._put(key, value, "--if-match", etag)
        except RuntimeError as error:
            if "PreconditionFailed" in str(error) or "412" in str(error):
                return False
            raise
        return True


# -- the run lock --------------------------------------------------------------------------------


def acquire_lock(store: Store, run_id: str, now: datetime, max_run_s: int) -> None:
    """Take the environment's single canary lock.

    The holder writes when its own run must be over (`expires_at`, from its own plan), so a run
    with a shorter plan can never judge a longer live run stale. A stale lock is taken over with
    a conditional overwrite of the exact version read, so two runs cannot both take it.
    """
    body = {
        "run_id": run_id,
        "taken_at": now.isoformat(),
        "expires_at": (now + timedelta(seconds=max_run_s)).isoformat(),
    }
    if store.create_json(LOCK_KEY, body):
        return
    held, etag = store.get_with_etag(LOCK_KEY)
    if held is None:  # released between the two calls
        if store.create_json(LOCK_KEY, body):
            return
        raise LockHeld("another canary run took the lock first")
    try:
        expires = datetime.fromisoformat(held["expires_at"])
    except (KeyError, TypeError, ValueError):
        expires = None  # unreadable lock: stale only after the longest any run may take
        try:
            expires = datetime.fromisoformat(held.get("taken_at", "")) + timedelta(
                seconds=LOCK_FALLBACK_S
            )
        except (TypeError, ValueError):
            pass
    if expires is not None and now <= expires:
        raise LockHeld(
            f"canary run {held.get('run_id', '?')} holds the lock until {expires.isoformat()}"
        )
    if not store.replace_json(LOCK_KEY, body, etag):
        raise LockHeld("another canary run took the stale lock first")


# A lock without its own expiry is stale only after the longest run the release project allows.
LOCK_FALLBACK_S = 5 * 3600


def release_lock(store: Store, run_id: str) -> None:
    held = store.get_json(LOCK_KEY) or {}
    if held.get("run_id") == run_id:
        store.delete(LOCK_KEY)


class LockHeld(RuntimeError):
    """Another canary run is active in this environment."""


# -- results -------------------------------------------------------------------------------------


def result_key(record: dict) -> str:
    day = record["started_at"][:10]
    return f"{RESULTS_PREFIX}{day}/{record['run_id']}.json"


def mark_gpu_start(store: Store, day: str, run_id: str, app: str) -> None:
    """Written before a GPU app is deployed, so a run killed before it records its result still
    counts against max_gpu_runs_per_day."""
    store.put_json(f"{GPU_STARTS_PREFIX}{day}/{run_id}.json", {"run_id": run_id, "app": app})


def gpu_runs_on(store: Store, day: str) -> int:
    runs = {
        key.rsplit("/", 1)[-1].removesuffix(".json")
        for key in store.keys(f"{GPU_STARTS_PREFIX}{day}/")
    }
    for key in store.keys(f"{RESULTS_PREFIX}{day}/"):
        record = store.get_json(key) or {}
        if record.get("gpu_deployed"):
            runs.add(str(record.get("run_id", key)))
    return len(runs)


def recent_records(store: Store, days: list[str]) -> list[dict]:
    records = []
    for day in days:
        for key in store.keys(f"{RESULTS_PREFIX}{day}/"):
            record = store.get_json(key)
            if record:
                records.append(record)
    return sorted(records, key=lambda r: r.get("started_at", ""))


# -- metrics -------------------------------------------------------------------------------------


class Metrics:
    """Collects metric data; `flush` sends it."""

    def __init__(self, env: str):
        self.env, self.data = env, []

    def add(self, name: str, value: float, unit: str = "Seconds", **dimensions: str) -> None:
        dims = [{"Name": "Environment", "Value": self.env}]
        dims += [{"Name": k, "Value": v} for k, v in sorted(dimensions.items()) if v]
        self.data.append(
            {
                "MetricName": name,
                "Value": float(value),
                "Unit": unit,
                "Dimensions": dims,
                "Timestamp": datetime.now(UTC).isoformat(timespec="seconds"),
            }
        )

    def flush(self) -> None:
        self.data = []


class CloudWatchMetrics(Metrics):
    def __init__(self, env: str, aws: AwsCall = aws_cli):
        super().__init__(env)
        self.aws = aws

    def flush(self) -> None:
        for start in range(0, len(self.data), 500):
            self.aws(
                "cloudwatch",
                "put-metric-data",
                "--namespace",
                NAMESPACE,
                "--metric-data",
                json.dumps(self.data[start : start + 500]),
            )
        self.data = []
