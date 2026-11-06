"""Separate-process FakeEngine checkpoint fixture; no GPU or production engine hooks."""

import base64
import json
import sys
from dataclasses import asdict
from pathlib import Path

from semaphore_adapters.adapter import DuplexSessionAdapter
from semaphore_adapters.checkpoint import MemorySnapshotStore, SnapshotManifest
from semaphore_adapters.fake_engine import FakeEngine
from semaphore_adapters.model_profile import load_profile

profile = load_profile(Path(__file__).parents[2] / "adapters/profiles/fake_duplex.yaml")
engine = FakeEngine(profile.engine_capabilities, chunk_bytes=2)
adapter = DuplexSessionAdapter("checkpoint-session", profile, engine)
store = MemorySnapshotStore()
marker = b"private-test-pending-audio"

if sys.argv[1] == "export":
    adapter.send("input_audio_buffer.append", marker)
    adapter.send("input_audio_buffer.commit", b"")
    adapter.checkpoint(store, 7)
    manifest = store.manifests(adapter.session_id)[-1]
    print(
        json.dumps(
            {
                "manifest": asdict(manifest),
                "blob": base64.b64encode(store.get_blob(manifest.blob_ref)).decode(),
            }
        )
    )
elif sys.argv[1] == "restore":
    record = json.load(sys.stdin)
    blob = base64.b64decode(record["blob"], validate=True)
    manifest = SnapshotManifest(**record["manifest"])
    ref = store.put_blob(adapter.session_id, blob)
    manifest = SnapshotManifest(**{**asdict(manifest), "blob_ref": ref})
    store.commit_manifest(manifest)
    restored = adapter.restore(store)
    engine.advance_ms(1000)
    output = b"".join(
        f.payload_json for f in adapter.drain() if f.kind == "response.output_audio.delta"
    )
    if output != marker or restored.source_seq != 7:
        raise RuntimeError("fake checkpoint did not preserve pending output/cursor")
    print("restored-pending-output")
else:
    raise RuntimeError("unknown fixture operation")
