"""Full-duplex probe for Moshi's wire protocol (S3 second-stack check).

Frames are binary with a kind byte: 0x00 handshake (server first), 0x01 + Opus audio,
0x02 + UTF-8 text. The probe streams audio in real time and passes only if model audio
arrives while input is still being sent (true duplex), and that audio is not silent.
The codec is injectable so the framing and the duplex criterion are testable on CPU.
"""

import asyncio
import math
import struct
import time

HANDSHAKE, AUDIO, TEXT = 0x00, 0x01, 0x02
RATE = 24000
FRAME = 1920  # 80 ms at 24 kHz, Moshi's frame size


def tone(seconds, rate=RATE):
    """Mono PCM16 test signal; content is irrelevant to the transport check."""
    n = int(seconds * rate)
    return b"".join(
        struct.pack("<h", int(8000 * math.sin(2 * math.pi * 220 * i / rate))) for i in range(n)
    )


def peak(pcm):
    """Largest absolute PCM16 sample."""
    count = len(pcm) // 2
    return max((abs(v) for v in struct.unpack(f"<{count}h", pcm[: count * 2])), default=0)


class SphnCodec:
    """Opus via the sphn library shipped in the Moshi image."""

    def __init__(self):
        """Open one streaming encoder and decoder at 24 kHz."""
        import numpy as np
        import sphn

        self.np = np
        self.writer = sphn.OpusStreamWriter(RATE)
        self.reader = sphn.OpusStreamReader(RATE)

    def encode(self, pcm):
        """PCM16 in, Opus bytes out (possibly empty until a page completes)."""
        samples = self.np.frombuffer(pcm, dtype="<i2").astype("float32") / 32768.0
        return self.writer.append_pcm(samples)

    def decode(self, data):
        """Opus bytes in, PCM16 out."""
        out = self.reader.append_bytes(data)
        return (self.np.clip(out, -1, 1) * 32767).astype("<i2").tobytes()


async def duplex_session(url, headers, codec, seconds=6.0, connect=None, deadline=60.0):
    """Stream `seconds` of audio in real time; record overlap of input and model output."""
    if connect is None:
        from websockets.asyncio.client import connect
    result = {"handshake": False, "audio_bytes": 0, "text": "", "frames_sent": 0}
    pcm = tone(seconds)
    async with connect(url, additional_headers=headers, max_size=None) as ws:
        first = await asyncio.wait_for(ws.recv(), timeout=deadline)
        if not isinstance(first, bytes) or first[:1] != bytes([HANDSHAKE]):
            raise ValueError("moshi_handshake_missing")
        result["handshake"] = True
        decoded = bytearray()
        sending = {"done_at": None}
        first_audio = {"at": None}

        async def send():
            start = time.monotonic()
            for i in range(0, len(pcm), FRAME * 2):
                data = codec.encode(pcm[i : i + FRAME * 2])
                if data:
                    await ws.send(bytes([AUDIO]) + data)
                    result["frames_sent"] += 1
                target = start + (i // 2 + FRAME) / RATE
                await asyncio.sleep(max(0.0, target - time.monotonic()))
            sending["done_at"] = time.monotonic()

        async def receive():
            while True:
                message = await ws.recv()
                if not isinstance(message, bytes) or not message:
                    continue
                kind, payload = message[0], message[1:]
                if kind == AUDIO:
                    if first_audio["at"] is None:
                        first_audio["at"] = time.monotonic()
                    result["audio_bytes"] += len(payload)
                    decoded.extend(codec.decode(payload))
                elif kind == TEXT:
                    result["text"] += payload.decode("utf-8", "replace")

        receiver = asyncio.create_task(receive())
        try:
            await asyncio.wait_for(send(), timeout=deadline)
            await asyncio.sleep(1.0)  # let in-flight output arrive
        finally:
            receiver.cancel()
            await asyncio.gather(receiver, return_exceptions=True)
        result["overlap"] = first_audio["at"] is not None and first_audio["at"] < sending["done_at"]
        result["decoded_bytes"] = len(decoded)
        result["peak_pcm16"] = peak(bytes(decoded))
    result["status"] = "pass" if result["overlap"] and result["peak_pcm16"] > 0 else "fail"
    return result
