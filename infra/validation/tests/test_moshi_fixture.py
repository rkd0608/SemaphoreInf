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
