"""Build-time proof that the ASR image can decode WAV and load vLLM's Whisper model code."""

import importlib.metadata
import io
import sys
import wave

EXPECTED = {"av": "19.1.0", "scipy": "1.18.1", "soundfile": "0.14.0", "soxr": "1.2.0"}


def main() -> None:
    """Fail the build unless the audio stack and Whisper model code import and work."""
    for package, want in EXPECTED.items():
        got = importlib.metadata.version(package)
        if got != want:
            sys.exit(f"check_asr: FAIL: {package} is {got}, expected {want}")
    import numpy as np
    import soundfile
    import soxr
    import vllm.model_executor.models.whisper as whisper
    import vllm.multimodal.media.audio as loader  # what the transcription endpoint uses

    buffer = io.BytesIO()
    with wave.open(buffer, "wb") as wav:
        wav.setnchannels(1)
        wav.setsampwidth(2)
        wav.setframerate(16000)
        wav.writeframes((np.sin(np.arange(16000) / 8) * 8000).astype("<i2").tobytes())
    audio, rate = soundfile.read(io.BytesIO(buffer.getvalue()))
    resampled = soxr.resample(audio, rate, 24000)
    if rate != 16000 or len(audio) != 16000 or abs(len(resampled) - 24000) > 2:
        sys.exit("check_asr: FAIL: WAV decode or resample gave the wrong shape")
    print(f"check_asr: OK ({whisper.WhisperForConditionalGeneration.__name__}, {loader.__name__})")


if __name__ == "__main__":
    main()
