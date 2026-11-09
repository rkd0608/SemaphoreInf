"""Build the pinned Moshi probe input for the S4.5 workload (ADR-062 data-driven probe).

Moshi's client sends Ogg-Opus pages, each prefixed with the 0x01 audio kind byte. This encodes a
synthetic, speech-band signal with ffmpeg/libopus at 24 kHz mono, splits the Ogg stream at page
boundaries, and writes {setup, media} message lists: the two header pages (OpusHead, OpusTags)
are sent once as setup; audio pages are the media cycle. It is long enough that a 10-minute
session never repeats a page. Content is synthetic, not a quality benchmark.

    python -m infra.validation.moshi_fixture --seconds 600 --output <fixture.json>
"""

import argparse
import base64
import hashlib
import json
import subprocess
import tempfile
from pathlib import Path

AUDIO_KIND = b"\x01"


def ogg_pages(data):
    """Split an Ogg stream into whole pages; refuse anything that is not page-aligned."""
    pages, offset = [], 0
    while offset < len(data):
        if data[offset : offset + 4] != b"OggS" or len(data) < offset + 27:
            raise ValueError(f"not a page-aligned Ogg stream at byte {offset}")
        segments = data[offset + 26]
        table = data[offset + 27 : offset + 27 + segments]
        end = offset + 27 + segments + sum(table)
        if end > len(data):
            raise ValueError("truncated Ogg page")
        pages.append(data[offset:end])
        offset = end
    return pages


def encode(seconds):
    """Synthetic speech-band input: a slow pitch sweep plus light noise, Ogg-Opus 24 kHz mono."""
    with tempfile.TemporaryDirectory() as tmp:
        out = Path(tmp) / "input.ogg"
        subprocess.run(
            [
                "ffmpeg",
                "-hide_banner",
                "-loglevel",
                "error",
                "-y",
                "-f",
                "lavfi",
                "-i",
                f"sine=frequency=180:beep_factor=3:duration={seconds}",
                "-f",
                "lavfi",
                "-i",
                f"anoisesrc=duration={seconds}:amplitude=0.02",
                "-filter_complex",
                "amix=inputs=2:normalize=0,volume=0.6",
                "-ar",
                "24000",
                "-ac",
                "1",
                "-c:a",
                "libopus",
                "-b:a",
                "16k",
                "-frame_duration",
                "20",
                "-page_duration",
                "80000",
                str(out),
            ],
            check=True,
            timeout=600,
        )
        return out.read_bytes()


def fixture(data, seconds):
    """Probe messages plus provenance for an encoded stream."""
    pages = ogg_pages(data)
    if len(pages) < 3 or b"OpusHead" not in pages[0] or b"OpusTags" not in pages[1]:
        raise ValueError("stream lacks the OpusHead/OpusTags header pages")

    def message(page):
        return {"base64": base64.b64encode(AUDIO_KIND + page).decode()}

    return {
        "purpose": "S4.5 Moshi probe input (synthetic speech-band signal; not a quality test)",
        "seconds": seconds,
        "stream_sha256": hashlib.sha256(data).hexdigest(),
        "pages": len(pages),
        "setup": [message(p) for p in pages[:2]],
        "media": [message(p) for p in pages[2:]],
    }


def main():
    """Encode, split and write the fixture; print its hash."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--seconds", type=int, default=600)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    data = fixture(encode(args.seconds), args.seconds)
    body = json.dumps(data, separators=(",", ":")).encode()
    args.output.write_bytes(body)
    print(json.dumps({"fixture_sha256": hashlib.sha256(body).hexdigest(), "pages": data["pages"]}))


if __name__ == "__main__":
    main()
