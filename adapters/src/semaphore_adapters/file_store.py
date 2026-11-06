"""Durable local snapshot staging: fsync blob, then atomically publish a manifest."""

import fcntl
import hashlib
import json
import os
import tempfile
from dataclasses import asdict
from pathlib import Path

from .checkpoint import SnapshotManifest


class FileSnapshotStore:
    """Manifest-last NVMe store with cross-process publication serialization."""

    def __init__(self, root: str | Path) -> None:
        """Create a private staging directory."""
        self.root = Path(root)
        self.root.mkdir(parents=True, exist_ok=True, mode=0o700)

    def _session(self, session_id: str) -> Path:
        path = self.root / hashlib.sha256(session_id.encode()).hexdigest()
        path.mkdir(exist_ok=True, mode=0o700)
        return path

    def _atomic(self, path: Path, data: bytes) -> None:
        fd, name = tempfile.mkstemp(dir=path.parent)
        try:
            with os.fdopen(fd, "wb") as stream:
                stream.write(data)
                stream.flush()
                os.fsync(stream.fileno())
            os.replace(name, path)
            directory = os.open(path.parent, os.O_RDONLY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
        finally:
            Path(name).unlink(missing_ok=True)

    def put_blob(self, session_id: str, blob: bytes) -> str:
        """Durably store a content-addressed blob without exposing it as a checkpoint."""
        path = self._session(session_id) / (hashlib.sha256(blob).hexdigest() + ".blob")
        self._atomic(path, blob)
        return str(path.relative_to(self.root))

    def get_blob(self, blob_ref: str) -> bytes:
        """Read only references confined to this store."""
        path = (self.root / blob_ref).resolve()
        if not path.is_relative_to(self.root.resolve()):
            raise KeyError("blob reference escapes store")
        try:
            return path.read_bytes()
        except OSError as exc:
            raise KeyError(blob_ref) from exc

    def manifests(self, session_id: str) -> tuple[SnapshotManifest, ...]:
        """Read complete manifest records; torn/corrupt records cannot hide older snapshots."""
        records = []
        for path in sorted(self._session(session_id).glob("*.manifest")):
            try:
                record = SnapshotManifest(**json.loads(path.read_bytes()))
            except (ValueError, TypeError):
                continue
            if record.session_id == session_id:
                records.append(record)
        return tuple(records)

    def commit_manifest(self, manifest: SnapshotManifest) -> None:
        """Serialize monotone publication and atomically expose a fully written blob."""
        directory = self._session(manifest.session_id)
        with (directory / ".lock").open("a+b") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            blob = self.get_blob(manifest.blob_ref)
            if (
                len(blob) != manifest.byte_size
                or hashlib.sha256(blob).hexdigest() != manifest.sha256
            ):
                raise ValueError("manifest does not match stored blob")
            previous = self.manifests(manifest.session_id)
            if previous and (
                manifest.lease_epoch < previous[-1].lease_epoch
                or manifest.state_epoch <= previous[-1].state_epoch
                or manifest.source_seq < previous[-1].source_seq
            ):
                raise ValueError("stale checkpoint publication")
            self._atomic(
                directory / f"{manifest.state_epoch:020d}.manifest",
                json.dumps(asdict(manifest), sort_keys=True).encode(),
            )
