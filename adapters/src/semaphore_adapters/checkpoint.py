"""Snapshot manifest-last protocol + restore verifier (plan 02 sec 11; ADR-012; F13/F14/CH-12).

Rules implemented here (invariant I5):
- **Manifest last**: a snapshot's state blob is written and stored BEFORE its manifest record;
  a manifest therefore always names a complete blob (CH-30 crash-during-checkpoint leaves the
  PREVIOUS manifest valid and the partial blob invisible).
- **Verify on restore**: manifest CRC + ``state_schema_version`` are re-checked against the blob
  before state is applied. A corrupt newest manifest falls back to the PREVIOUS manifest
  (F14/CH-12); nothing valid => honest ``state_unrecoverable`` (never a silent cold restart).
- **Schema honesty**: a blob carrying a different ``state_schema_version`` than the profile
  declares cannot be migrated by the Wave-2 adapter — the failure maps to the proto reason
  ``STATE_LOSS_REASON_SCHEMA_MIGRATION_FAILED`` (G4; events.proto). A declared bump is a
  conformance event, not a silent relabel of old state.
- Store abstraction stays tiny: object-store concretization (blob refs, KMS, IO caps) is the
  agent/runner lane's; the adapter lane defines ONLY the verification contract shared by every
  conformance test and the G2/G4 fixture runs.
"""

import hashlib
import json
import zlib
from dataclasses import asdict, dataclass
from typing import Protocol

__all__ = [
    "CrashDuringWriteStore",
    "MemorySnapshotStore",
    "RestoreFailure",
    "RestoredState",
    "SnapshotManifest",
    "SnapshotStore",
    "crc32_of",
    "make_blob",
    "parse_blob",
    "sha256_of",
    "snapshot",
    "state_blob_magic",
    "verify_and_restore",
]


class RestoreFailure(Exception):
    """Restore refused with a machine reason; maps onto proto state-loss reasons at the edge."""

    def __init__(self, proto_reason: str, detail: str) -> None:
        """Bind the proto reason name (``STATE_LOSS_REASON_*``) plus a human detail."""
        super().__init__(f"{proto_reason}: {detail}")
        self.proto_reason = proto_reason
        self.detail = detail


def state_blob_magic() -> bytes:
    """Blob-envelope magic prefix: versioned so a format change can never parse old snapshots."""
    return b"SEMASNAP1\n"


@dataclass(frozen=True, slots=True)
class SnapshotManifest:
    """The manifest-last record; written only after its blob is complete (CH-30 atomicity)."""

    session_id: str
    blob_ref: str
    byte_size: int
    crc32: int
    sha256: str
    state_schema_version: int
    state_epoch: int  # monotone per session, bumped per successful snapshot commit
    source_seq: int  # highest platform seq folded into state when the snapshot was taken
    lease_epoch: int = 0  # ownership generation; older owners cannot supersede newer snapshots

    def to_json_bytes(self) -> bytes:
        """Serialize deterministically for fixtures and object-store manifests."""
        return json.dumps(asdict(self), sort_keys=True, separators=(",", ":")).encode()


@dataclass(frozen=True, slots=True)
class RestoredState:
    """The verified restore result handed to the engine-rebind/restore path."""

    payload: bytes
    manifest: SnapshotManifest


class SnapshotStore(Protocol):
    """Blob + manifest store seam. Writes are ordered: blob first, manifest LAST."""

    def put_blob(self, session_id: str, blob: bytes) -> str:
        """Store a state blob and return its reference."""
        ...

    def commit_manifest(self, manifest: SnapshotManifest) -> None:
        """Publish the manifest AFTER its blob exists; makes the snapshot visible atomically."""
        ...

    def manifests(self, session_id: str) -> tuple[SnapshotManifest, ...]:
        """Return committed manifests oldest-first."""
        ...

    def get_blob(self, blob_ref: str) -> bytes:
        """Return the blob bytes for a manifest's blob_ref."""
        ...


class MemorySnapshotStore:
    """In-memory conformance/test store with exact manifest-last semantics."""

    def __init__(self) -> None:
        """Start with empty blob buckets and empty manifest lists per session."""
        self._blobs: dict[str, bytes] = {}
        self._manifests: dict[str, list[SnapshotManifest]] = {}
        self._blob_seq = 0

    def put_blob(self, session_id: str, blob: bytes) -> str:
        """Store ``blob``; the ref is addressable but not part of any snapshot until committed."""
        self._blob_seq += 1
        ref = f"{session_id}-blob-{self._blob_seq}"
        self._blobs[ref] = blob
        return ref

    def commit_manifest(self, manifest: SnapshotManifest) -> None:
        """Publish ``manifest`` atomically; refuses manifests whose blob is missing (ordering)."""
        if manifest.blob_ref not in self._blobs:
            raise ValueError(
                f"manifest for {manifest.blob_ref} references a blob that was never stored: "
                "manifest-last protocol violated"
            )
        previous = self._manifests.get(manifest.session_id, [])
        if previous and (
            manifest.state_epoch <= previous[-1].state_epoch
            or manifest.source_seq < previous[-1].source_seq
        ):
            raise ValueError("stale checkpoint publication")
        self._manifests.setdefault(manifest.session_id, []).append(manifest)

    def manifests(self, session_id: str) -> tuple[SnapshotManifest, ...]:
        """Return committed manifests oldest-first (restore walks newest-first)."""
        return tuple(self._manifests.get(session_id, ()))

    def get_blob(self, blob_ref: str) -> bytes:
        """Fetch a stored blob by ref."""
        try:
            return self._blobs[blob_ref]
        except KeyError as exc:
            raise KeyError(f"unknown blob ref {blob_ref}") from exc


class CrashDuringWriteStore(MemorySnapshotStore):
    """Fault store proving CH-30: blob written, manifest NOT committed => previous survives."""

    def __init__(self) -> None:
        """Start unarmed; :meth:`arm_crash_after_blob` arms the next commit to crash."""
        super().__init__()
        self.armed_crash_after_blob = False

    def arm_crash_after_blob(self) -> None:
        """Arm a one-shot crash: the next commit_manifest raises before publishing anything."""
        self.armed_crash_after_blob = True

    def commit_manifest(self, manifest: SnapshotManifest) -> None:
        """Simulate a crash between blob write and manifest publish: raise manifestless."""
        if self.armed_crash_after_blob:
            self.armed_crash_after_blob = False
            raise OSError("simulated crash during snapshot write (blob exists, no manifest)")
        super().commit_manifest(manifest)


def make_blob(state_schema_version: int, payload: bytes) -> bytes:
    """Wrap a state payload in the deterministic blob envelope (magic + schema version line)."""
    return state_blob_magic() + json.dumps({"v": state_schema_version}).encode() + b"\n" + payload


def parse_blob(blob: bytes) -> tuple[int, bytes]:
    """Unwrap an envelope into (schema_version, payload); non-envelope blobs are corrupt."""
    magic = state_blob_magic()
    if not blob.startswith(magic):
        raise RestoreFailure(
            "STATE_LOSS_REASON_CHECKPOINT_CORRUPT", "blob lacks SEMASNAP1 magic header"
        )
    try:
        header_end = blob.index(b"\n", len(magic))
        version = int(json.loads(blob[len(magic) : header_end])["v"])
    except (ValueError, KeyError, TypeError, json.JSONDecodeError) as exc:
        raise RestoreFailure(
            "STATE_LOSS_REASON_CHECKPOINT_CORRUPT", f"blob header unparsable: {exc}"
        ) from exc
    return version, blob[header_end + 1 :]


def crc32_of(blob: bytes) -> int:
    """CRC32 over the wrapped blob bytes (store/agent lanes may use CRC32C for real uploads)."""
    return zlib.crc32(blob) & 0xFFFFFFFF


def sha256_of(blob: bytes) -> str:
    """SHA-256 hex digest of the wrapped blob (bit-rot detector complementary to CRC)."""
    return hashlib.sha256(blob).hexdigest()


def snapshot(
    store: SnapshotStore,
    session_id: str,
    *,
    payload: bytes,
    state_schema_version: int,
    state_epoch: int,
    source_seq: int,
    lease_epoch: int = 0,
) -> SnapshotManifest:
    """Snapshot protocol: wrap payload -> put blob -> build digest manifest -> commit manifest.

    Args:
        store: Manifest-last store seam.
        session_id: Logical session owning the state.
        payload: State bytes as produced by the engine session record.
        state_schema_version: Profile-declared schema the blob is wrapped with.
        state_epoch: Monotone per-session snapshot counter (bumped per commit).
        source_seq: Highest platform seq folded into state (used by manifest verification).
        lease_epoch: Directory ownership generation that produced this snapshot.

    Returns:
        The committed manifest.
    """
    blob = make_blob(state_schema_version, payload)
    blob_ref = store.put_blob(session_id, blob)
    manifest = SnapshotManifest(
        session_id=session_id,
        blob_ref=blob_ref,
        byte_size=len(blob),
        crc32=crc32_of(blob),
        sha256=sha256_of(blob),
        state_schema_version=state_schema_version,
        state_epoch=state_epoch,
        source_seq=source_seq,
        lease_epoch=lease_epoch,
    )
    store.commit_manifest(manifest)
    return manifest


def verify_and_restore(
    store: SnapshotStore, session_id: str, *, declared_schema_version: int
) -> RestoredState:
    """Walk manifests newest-first, verify each, return the first VERIFIED state (F14 fallback).

    Checks per manifest: CRC32 + SHA-256 match the stored blob, the blob envelope parses, and
    the blob/declared schema versions agree with the profile's declaration. A dangling blob ref
    counts as a corrupt manifest and falls to the previous one.

    Raises:
        RestoreFailure: ``STATE_LOSS_REASON_SCHEMA_MIGRATION_FAILED`` when an intact blob
            carries a different schema version (not migratable by this adapter); or
            ``STATE_LOSS_REASON_STATE_UNRECOVERABLE`` when no manifest verifies at all.
    """
    for manifest in reversed(store.manifests(session_id)):
        try:
            blob = store.get_blob(manifest.blob_ref)
        except KeyError:
            continue  # dangling blob ref: corrupt manifest, fall to previous (F14)
        if (
            manifest.session_id != session_id
            or manifest.state_epoch < 1
            or manifest.source_seq < 0
            or len(blob) != manifest.byte_size
            or crc32_of(blob) != manifest.crc32
            or sha256_of(blob) != manifest.sha256
        ):
            continue  # bit-rot or torn blob: previous manifest (F14/CH-12)
        try:
            blob_schema, payload = parse_blob(blob)
        except RestoreFailure:
            continue
        if blob_schema != declared_schema_version or (
            manifest.state_schema_version != declared_schema_version
        ):
            raise RestoreFailure(
                "STATE_LOSS_REASON_SCHEMA_MIGRATION_FAILED",
                f"snapshot schema {blob_schema}/manifest {manifest.state_schema_version} "
                f"differs from declared {declared_schema_version}; not migratable",
            )
        return RestoredState(payload=payload, manifest=manifest)
    raise RestoreFailure(
        "STATE_LOSS_REASON_STATE_UNRECOVERABLE",
        f"no manifests verify for {session_id}; honest state loss (I5)",
    )
