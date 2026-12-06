"""The Moshi input fixture is a lossless, page-aligned split of a real Ogg-Opus stream."""

import base64
import shutil

import pytest

from infra.validation import moshi_fixture


@pytest.mark.skipif(shutil.which("ffmpeg") is None, reason="ffmpeg not installed")
def test_fixture_reassembles_the_exact_stream_with_headers_first():
    data = moshi_fixture.encode(3)
    fx = moshi_fixture.fixture(data, 3)
    pages = [base64.b64decode(m["base64"]) for m in fx["setup"] + fx["media"]]
    assert all(p[:1] == moshi_fixture.AUDIO_KIND for p in pages)
    assert b"".join(p[1:] for p in pages) == data  # lossless, page-aligned
    assert b"OpusHead" in pages[0] and b"OpusTags" in pages[1]
    assert len(fx["setup"]) == 2 and len(fx["media"]) >= 30  # ~80 ms pages over 3 s


def test_misaligned_stream_is_refused():
    with pytest.raises(ValueError):
        moshi_fixture.ogg_pages(b"OggS" + b"\x00" * 10)
    with pytest.raises(ValueError):
        moshi_fixture.ogg_pages(b"junk")


@pytest.mark.skipif(shutil.which("ffmpeg") is None, reason="ffmpeg not installed")
def test_speech_fixture_encodes_the_given_clip(tmp_path):
    """Plan 31 M0: the duplex voice probe can carry real (synthesized) speech."""
    import gzip
    import math
    import struct

    rate = moshi_fixture.SPEECH_RATE
    clip = tmp_path / "speech.pcm.gz"
    samples = [int(9000 * math.sin(2 * math.pi * 300 * i / rate)) for i in range(3 * rate)]
    clip.write_bytes(gzip.compress(struct.pack(f"<{len(samples)}h", *samples)))
    assert moshi_fixture.speech_seconds(clip) == 3
    data = moshi_fixture.encode(3, clip)
    fx = moshi_fixture.fixture(data, 3, "speech")
    pages = [base64.b64decode(m["base64"]) for m in fx["setup"] + fx["media"]]
    assert b"".join(p[1:] for p in pages) == data
    assert fx["purpose"] == "speech" and len(fx["media"]) >= 30


def test_pinned_duplex_speech_fixture_is_the_pinned_clip():
    import json
    from pathlib import Path

    root = Path(__file__).resolve().parents[1] / "fixtures"
    fx = json.loads((root / "duplex_speech_60s.json").read_text())
    assert fx["seconds"] == 60 and len(fx["setup"]) == 2
    assert "s5_moshi_speech.pcm.gz" in fx["purpose"]
    import hashlib

    clip = hashlib.sha256((root / "s5_moshi_speech.pcm.gz").read_bytes()).hexdigest()
    assert clip in fx["purpose"]
