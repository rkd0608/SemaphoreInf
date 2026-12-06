"""Build the pinned Moshi probe input for the S4.5 workload (ADR-062 data-driven probe).

Moshi's client sends Ogg-Opus pages, each prefixed with the 0x01 audio kind byte. This encodes a
synthetic, speech-band signal with ffmpeg/libopus at 24 kHz mono, splits the Ogg stream at page
boundaries, and writes {setup, media} message lists: the two header pages (OpusHead, OpusTags)
are sent once as setup; audio pages are the media cycle. It is long enough that a 10-minute
session never repeats a page. Content is synthetic, not a quality benchmark.

    python -m infra.validation.moshi_fixture --seconds 600 --output <fixture.json>

With --speech, the input is the pinned, locally synthesized speech instead (raw mono PCM16 at
24 kHz, gzip), so a full-duplex voice model such as Haru (Plan 31 M0) hears real words:

    python -m infra.validation.moshi_fixture \
        --speech infra/validation/fixtures/s5_moshi_speech.pcm.gz \
        --output infra/validation/fixtures/duplex_speech_60s.json
"""

import argparse
import base64
import gzip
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


SPEECH_RATE = 24000


def speech_seconds(path):
    """Length of a gzip mono PCM16 24 kHz clip, whole seconds; refuse a ragged sample."""
    with gzip.open(path, "rb") as stream:
        size = len(stream.read())
    if size % 2:
        raise ValueError("speech clip is not whole PCM16 samples")
    return size // (2 * SPEECH_RATE)


def encode(seconds, speech=None):
    """Ogg-Opus 24 kHz mono: the synthetic speech-band signal, or the given speech clip."""
    if speech is None:
        source = [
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
        ]
    else:
        source = ["-f", "s16le", "-ar", str(SPEECH_RATE), "-ac", "1", "-i", "pipe:0"]
    with tempfile.TemporaryDirectory() as tmp:
        out = Path(tmp) / "input.ogg"
        subprocess.run(
            [
                "ffmpeg",
                "-hide_banner",
                "-loglevel",
                "error",
                "-y",
                *source,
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
            input=gzip.decompress(Path(speech).read_bytes()) if speech else None,
        )
        return out.read_bytes()


def fixture(data, seconds, purpose=None):
    """Probe messages plus provenance for an encoded stream."""
    pages = ogg_pages(data)
    if len(pages) < 3 or b"OpusHead" not in pages[0] or b"OpusTags" not in pages[1]:
        raise ValueError("stream lacks the OpusHead/OpusTags header pages")

    def message(page):
        return {"base64": base64.b64encode(AUDIO_KIND + page).decode()}

    return {
        "purpose": purpose
        or "S4.5 Moshi probe input (synthetic speech-band signal; not a quality test)",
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
    parser.add_argument("--speech", type=Path, help="gzip mono PCM16 24 kHz speech to encode")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    if args.speech:
        seconds = speech_seconds(args.speech)
        purpose = (
            f"Full-duplex voice probe input: {args.speech.name} (locally synthesized speech, "
            f"sha256 {hashlib.sha256(args.speech.read_bytes()).hexdigest()})"
        )
        data = fixture(encode(seconds, args.speech), seconds, purpose)
    else:
        data = fixture(encode(args.seconds), args.seconds)
    body = json.dumps(data, separators=(",", ":")).encode()
    args.output.write_bytes(body)
    print(json.dumps({"fixture_sha256": hashlib.sha256(body).hexdigest(), "pages": data["pages"]}))


if __name__ == "__main__":
    main()
